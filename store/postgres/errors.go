// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package postgres

import (
	"cmp"
	"context"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/altessa-s/go-atlas/internal/sqldialect"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

// ErrPooledTimeoutDefaults indicates that an autocommit statement could run without a server-side timeout.
var ErrPooledTimeoutDefaults = errors.New("database role needs nonzero timeout defaults for pooled connections")

// ErrDatabaseMismatch indicates that pools or a transaction and pool belong to different databases.
var ErrDatabaseMismatch = errors.New("transaction belongs to a different database")

// ErrTLSCertificateVerification indicates that the server certificate failed TLS verification.
var ErrTLSCertificateVerification = errors.New("PostgreSQL TLS certificate verification failed")

var errInvalidDSN = errors.New("invalid PostgreSQL DSN")

// driverDiagnostic exposes only safe metadata for a statement failure.
type driverDiagnostic struct {
	safe    error
	class   classification
	matches []error
	// Internal operations also carry application errors from transaction bodies.
	// Keep their errors.Is contract without exposing their error chains.
	cause error
}

func (e *driverDiagnostic) Error() string    { return e.safe.Error() }
func (e *driverDiagnostic) GoString() string { return e.Error() }
func (e *driverDiagnostic) SQLState() string { return sqldialect.SQLState(e.safe) }

func (e *driverDiagnostic) Is(target error) bool {
	return slices.Contains(e.matches, target) || errors.Is(e.safe, target) || errors.Is(e.cause, target)
}

// As lets [errors.As] reach application error types that a transaction body returned, such as a validation error
// with a field path. Targets declared in driver, network, TLS, OS, I/O or database/sql packages, and interface
// targets (which would match the driver error itself), never match, so the cause's driver details stay hidden.
func (e *driverDiagnostic) As(target any) bool {
	return e.cause != nil && exposable(target) && errors.As(e.cause, target)
}

// hiddenPackages hold error types that may carry driver, connection or host details.
var hiddenPackages = [...]string{
	"github.com/jackc", "github.com/altessa-s/go-atlas/internal", "database/sql", "net", "crypto", "syscall", "os", "io",
}

func exposable(target any) bool {
	t := reflect.TypeOf(target)
	if t == nil || t.Kind() != reflect.Pointer {
		return false
	}
	t = t.Elem()
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	pkg := t.PkgPath()
	if t.Kind() == reflect.Interface || pkg == "" {
		return false
	}
	for _, hidden := range hiddenPackages {
		if pkg == hidden || strings.HasPrefix(pkg, hidden+"/") {
			return false
		}
	}
	return true
}

func diagnostic(op string, err error) error {
	if err == nil {
		return nil
	}
	d := newDiagnostic(op, err)
	d.cause = err
	return d
}

func newDiagnostic(op string, err error) *driverDiagnostic {
	d := &driverDiagnostic{safe: sqldialect.SafeError(nil, op, err), class: classifyCommon(err)}
	for _, target := range [...]error{
		context.Canceled, context.DeadlineExceeded, sql.ErrNoRows, sql.ErrConnDone, sql.ErrTxDone, driver.ErrBadConn,
		coreerrs.ErrNotFound, coreerrs.ErrAlreadyExists, coreerrs.ErrConflict, coreerrs.ErrInvalidArgument,
		coreerrs.ErrFailedPrecondition, coreerrs.ErrUnavailable, coreerrs.ErrBusy,
		ErrTLSCertificateVerification,
	} {
		if errors.Is(err, target) {
			d.matches = append(d.matches, target)
		}
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok && !errors.Is(d, ErrTLSCertificateVerification) {
		d.matches = append(d.matches, ErrTLSCertificateVerification)
	}
	if d.class.kind != Unknown {
		d.matches = append(d.matches, d.class.kind)
	}
	if errors.Is(d, context.Canceled) || d.class.queryCanceled && d.class.kind == Unknown {
		d.matches = append(d.matches, Canceled)
	}
	network, _ := errors.AsType[net.Error](err)
	if errors.Is(d, context.DeadlineExceeded) || d.class.kind == StatementTimeout ||
		errors.Is(err, Timeout) || pgconn.Timeout(err) || (network != nil && network.Timeout()) {
		d.matches = append(d.matches, Timeout)
	}
	switch d.class.kind {
	case Unique:
		d.matches = append(d.matches, coreerrs.ErrAlreadyExists)
	case ForeignKey, Check:
		d.matches = append(d.matches, coreerrs.ErrFailedPrecondition)
	case ConnectionBeforeSend, ConnectionLost:
		d.matches = append(d.matches, coreerrs.ErrUnavailable)
	default:
		// The remaining kinds have no equivalent core class.
	}
	return d
}

// Diagnostic returns a storage-boundary error with the operation, Go error type
// and validated SQLSTATE. It discards the cause and its text. Use [Classify] for
// the kind and constraint name, and [errors.Is] for [ErrorKind] values, matching
// core error classes and context cancellation or deadline errors. A nil err
// returns nil.
func Diagnostic(op string, err error) error {
	if err == nil {
		return nil
	}
	return newDiagnostic(op, err)
}

// ErrorKind identifies PostgreSQL diagnostics useful at a storage boundary.
type ErrorKind string

const (
	// Unknown indicates an unrecognized error or nil.
	Unknown ErrorKind = ""
	// Unique identifies a unique constraint violation (23505).
	Unique ErrorKind = "unique"
	// ForeignKey identifies a foreign key violation (23503).
	ForeignKey ErrorKind = "foreign_key"
	// Check identifies a check constraint violation (23514).
	Check ErrorKind = "check"
	// Serialization indicates the whole transaction can be retried (40001).
	Serialization ErrorKind = "serialization"
	// Deadlock indicates the whole transaction can be retried (40P01).
	Deadlock ErrorKind = "deadlock"
	// ConnectionBeforeSend means the driver guarantees the statement was never sent. This includes
	// connection setup failures reported by pgx, such as PostgreSQL refusing a session with SQLSTATE 53300
	// (too_many_connections).
	ConnectionBeforeSend ErrorKind = "connection_before_send"
	// ConnectionLost means the server may have executed the statement.
	ConnectionLost ErrorKind = "connection_lost"
	// StatementTimeout identifies a server statement_timeout diagnostic.
	StatementTimeout ErrorKind = "statement_timeout"
	// Timeout identifies a client context deadline expiry. Diagnostics also
	// match Timeout for a server statement or network timeout.
	Timeout ErrorKind = "timeout"
	// Canceled identifies request cancellation. Classify also uses it for
	// deadline expiry and recognized server cancel messages.
	Canceled ErrorKind = "canceled"
	// LockTimeout identifies a lock not acquired within lock_timeout or under NOWAIT (55P03). An explicit
	// transaction enters a failed state. A successful rollback to a savepoint lets the outer transaction
	// continue. [ErrorKind.RetryableTransaction] reports false.
	LockTimeout ErrorKind = "lock_timeout"
	// PoolClosed identifies a statement issued on a closed [sql.DB].
	PoolClosed ErrorKind = "pool_closed"
)

// Error makes a known ErrorKind usable as a target for [errors.Is] on diagnostics.
func (k ErrorKind) Error() string { return string(k) }

// RetryableTransaction reports whether PostgreSQL aborted a transaction for a serialization failure or deadlock.
func (k ErrorKind) RetryableTransaction() bool { return k == Serialization || k == Deadlock }

// Classify returns the error kind and, for integrity violations, the constraint name.
// PostgreSQL uses SQLSTATE 57014 for both a statement timeout and user cancellation.
// The timeout distinction without a caller context requires English server messages (lc_messages=C);
// prefer [ClassifyContext] when the operation context is available.
func Classify(err error) (ErrorKind, string) {
	if err == nil {
		return Unknown, ""
	}
	if coreerrs.IsContextCanceledOrDeadlineExceeded(err) {
		return Canceled, ""
	}
	class := classifyCommon(err)
	return class.kind, class.constraint
}

// ClassifyContext classifies err using ctx to disambiguate SQLSTATE 57014
// independently of PostgreSQL's server message locale: a context deadline
// yields [Timeout], cancellation yields [Canceled], and an active or nil
// context yields [StatementTimeout].
func ClassifyContext(ctx context.Context, err error) (ErrorKind, string) {
	if err == nil {
		return Unknown, ""
	}
	if coreerrs.IsContextDeadlineExceeded(err) {
		return Timeout, ""
	}
	if coreerrs.IsContextCanceled(err) {
		return Canceled, ""
	}
	class := classifyCommon(err)
	if class.queryCanceled {
		var ctxErr error
		if ctx != nil {
			ctxErr = ctx.Err()
		}
		switch {
		case errors.Is(ctxErr, context.DeadlineExceeded):
			return Timeout, ""
		case errors.Is(ctxErr, context.Canceled):
			return Canceled, ""
		default:
			return StatementTimeout, ""
		}
	}
	return class.kind, class.constraint
}

type classification struct {
	kind          ErrorKind
	constraint    string
	queryCanceled bool // SQLSTATE 57014 is shared by statement timeout and cancellation.
}

func classifyCommon(err error) classification {
	if sqldialect.IsDBClosed(err) {
		return classification{kind: PoolClosed}
	}
	if _, ok := errors.AsType[*pgconn.ConnectError](err); ok || errors.Is(err, sqldialect.ErrConnectionSetup) {
		return classification{kind: ConnectionBeforeSend}
	}
	if d, ok := errors.AsType[*driverDiagnostic](err); ok && (d.class.kind != Unknown || d.class.queryCanceled) {
		return d.class
	}
	e, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		e = &pgconn.PgError{Code: sqldialect.SQLState(err)}
	}

	switch e.Code {
	case "23505":
		return classification{kind: Unique, constraint: e.ConstraintName}
	case "23503":
		return classification{kind: ForeignKey, constraint: e.ConstraintName}
	case "23514":
		return classification{kind: Check, constraint: e.ConstraintName}
	case "40001":
		return classification{kind: Serialization}
	case "40P01":
		return classification{kind: Deadlock}
	case "55P03":
		return classification{kind: LockTimeout}
	case "57014":
		class := classification{queryCanceled: true}
		switch {
		case strings.Contains(e.Message, "statement timeout"):
			class.kind = StatementTimeout
		case strings.Contains(e.Message, "user request"):
			class.kind = Canceled
		}
		return class
	case "57P01", "57P02", "57P03":
		return classification{kind: ConnectionLost}
	}
	severity := cmp.Or(e.SeverityUnlocalized, e.Severity)
	if strings.HasPrefix(e.Code, "08") || severity == "FATAL" || severity == "PANIC" {
		return classification{kind: ConnectionLost}
	}
	if sqldialect.SafeToRetry(err) {
		return classification{kind: ConnectionBeforeSend}
	}

	network, ok := errors.AsType[net.Error](err)
	if (ok && !errors.Is(network, context.DeadlineExceeded)) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, pgconn.ErrConnClosed) {
		return classification{kind: ConnectionLost}
	}
	return classification{}
}

// UniqueViolation returns the violated unique constraint or index name.
func UniqueViolation(err error) (string, bool) {
	kind, name := Classify(err)
	if kind == Unique {
		return name, true
	}
	return "", false
}

// IsUniqueViolation reports whether err is a unique constraint violation.
func IsUniqueViolation(err error) bool {
	_, ok := UniqueViolation(err)
	return ok
}

// IsRetryable reports whether PostgreSQL aborted the transaction for a
// serialization failure or deadlock. Replay requires a replay-safe transaction.
func IsRetryable(err error) bool {
	kind, _ := Classify(err)
	return kind.RetryableTransaction()
}

// ResourceError maps absent and duplicate resources to application-supplied errors.
// A duplicate preserves the server diagnostic for constraint inspection.
// Pass a [Diagnostic] as err when the result crosses a storage boundary.
func ResourceError(err, missing, duplicate error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return missing
	}
	if _, ok := UniqueViolation(err); ok {
		return errors.Join(duplicate, err)
	}
	return err
}
