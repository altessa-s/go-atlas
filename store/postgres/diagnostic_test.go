// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/sqldialect"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

func TestDiagnostic(t *testing.T) {
	t.Parallel()

	require.NoError(t, Diagnostic("insert widget", nil))

	cause := &pgconn.PgError{Code: "23505", Message: "duplicate key value password=secret", ConstraintName: "widgets_pkey"}
	err := Diagnostic("insert widget", cause)

	require.Equal(t, "insert widget failed (*pgconn.PgError, SQLSTATE 23505)", err.Error())
	require.Equal(t, "23505", sqldialect.SQLState(err))
	require.NotContains(t, err.Error(), "secret")
	require.NotErrorIs(t, err, cause)
	require.Nil(t, errors.Unwrap(err))
	var pgErr *pgconn.PgError
	require.False(t, errors.As(err, &pgErr))
	require.ErrorIs(t, err, Unique)
	require.ErrorIs(t, err, coreerrs.ErrAlreadyExists)
	require.True(t, IsUniqueViolation(err))

	kind, constraint := Classify(err)
	require.Equal(t, Unique, kind)
	require.Equal(t, "widgets_pkey", constraint)

	plain := Diagnostic("read widget", errors.New("dial postgres://user:secret@host"))
	require.Equal(t, "read widget failed (*errors.errorString)", plain.Error())
	missing := errors.New("widget not found")
	require.ErrorIs(t, ResourceError(Diagnostic("read widget", sql.ErrNoRows), missing, nil), missing)
}

func TestDiagnosticClasses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		cause   error
		kind    ErrorKind
		matches []error
	}{
		{"foreign key", &pgconn.PgError{Code: "23503", ConstraintName: "parent"}, ForeignKey, []error{coreerrs.ErrFailedPrecondition}},
		{"check", &pgconn.PgError{Code: "23514", ConstraintName: "positive"}, Check, []error{coreerrs.ErrFailedPrecondition}},
		{"serialization", &pgconn.PgError{Code: "40001"}, Serialization, nil},
		{"deadlock", stateOnly("40P01"), Deadlock, nil},
		{"lock not available", stateOnly("55P03"), LockNotAvailable, nil},
		{"server cancellation", &pgconn.PgError{Code: "57014", Message: "canceling statement due to user request"}, Canceled, nil},
		{"localized cancellation", stateOnly("57014"), Unknown, []error{Canceled}},
		{"statement timeout", &pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}, StatementTimeout, []error{Timeout}},
		{"client cancellation", errors.Join(context.Canceled, &pgconn.PgError{Code: "40001"}), Canceled, []error{context.Canceled}},
		{"client deadline", context.DeadlineExceeded, Canceled, []error{Timeout, context.DeadlineExceeded}},
		{"connection before send", &pgconn.ConnectError{}, ConnectionBeforeSend, []error{coreerrs.ErrUnavailable}},
		{"connection loss", &pgconn.PgError{Code: "08006"}, ConnectionLost, []error{coreerrs.ErrUnavailable}},
		{"network loss", io.ErrUnexpectedEOF, ConnectionLost, []error{coreerrs.ErrUnavailable}},
		{"network timeout", &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, ConnectionLost, []error{Timeout, coreerrs.ErrUnavailable}},
		{"unknown", stateOnly("XX000"), Unknown, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := fmt.Errorf("repository: %w", Diagnostic("execute", tc.cause))
			var pgErr *pgconn.PgError
			var connErr *pgconn.ConnectError
			require.False(t, errors.As(err, &pgErr))
			require.False(t, errors.As(err, &connErr))
			kind, constraint := Classify(err)
			rawKind, rawConstraint := Classify(tc.cause)
			require.Equal(t, tc.kind, kind)
			require.Equal(t, rawKind, kind)
			require.Equal(t, rawConstraint, constraint)
			require.Equal(t, kind.RetryableTransaction(), IsRetryable(err))
			if kind == Unknown {
				require.NotErrorIs(t, err, Unknown)
			} else if !errors.Is(tc.cause, context.DeadlineExceeded) {
				require.ErrorIs(t, err, kind)
			}
			for _, target := range tc.matches {
				require.ErrorIs(t, err, target)
			}
			require.Equal(t, errors.Is(tc.cause, context.Canceled), errors.Is(err, context.Canceled))
			require.Equal(t, errors.Is(tc.cause, context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded))
		})
	}
}

func TestDiagnosticClassifyContext(t *testing.T) {
	t.Parallel()
	err := Diagnostic("query", stateOnly("57014"))
	active, _ := ClassifyContext(t.Context(), err)
	require.Equal(t, StatementTimeout, active)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	canceled, _ := ClassifyContext(ctx, err)
	require.Equal(t, Canceled, canceled)
	expired, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	timeout, _ := ClassifyContext(expired, err)
	require.Equal(t, Timeout, timeout)
	deadline, _ := ClassifyContext(t.Context(), Diagnostic("query", context.DeadlineExceeded))
	require.Equal(t, Timeout, deadline)
	require.NotErrorIs(t, Diagnostic("query", context.DeadlineExceeded), ConnectionLost)
}
