// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package postgres

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

type bodyError struct{ Field string }

func (e *bodyError) Error() string { return "invalid " + e.Field }

func TestTransactionBodyKeepsApplicationErrorTypes(t *testing.T) {
	t.Parallel()

	app := &bodyError{Field: "templates[0].body"}
	err := diagnostic("transaction body", fmt.Errorf("publish: %w", app))

	got, ok := errors.AsType[*bodyError](err)
	require.True(t, ok, "errors.As must reach an application error returned by the transaction body")
	require.Same(t, app, got)
	require.ErrorIs(t, err, app)
	require.Equal(t, "transaction body failed (*fmt.wrapError)", err.Error())

	field := coreerrs.NewFieldError("body", "references a sensitive parameter")
	_, ok = errors.AsType[*coreerrs.FieldError](diagnostic("transaction body", field))
	require.True(t, ok)
}

func TestTransactionBodyStillHidesDriverErrors(t *testing.T) {
	t.Parallel()

	pgErr := &pgconn.PgError{Code: "23505", Message: "duplicate key value password=secret"}
	netErr := &net.OpError{Op: "read", Err: errors.New("connection reset by 10.0.0.7")}
	tlsErr := &tls.CertificateVerificationError{Err: errors.New("x509 secret detail")}
	body := errors.Join(&bodyError{Field: "x"}, pgErr, netErr, tlsErr)
	err := diagnostic("transaction body", body)

	var pg *pgconn.PgError
	require.False(t, errors.As(err, &pg))
	var op *net.OpError
	require.False(t, errors.As(err, &op))
	var cert *tls.CertificateVerificationError
	require.False(t, errors.As(err, &cert))
	var asInterface net.Error
	require.False(t, errors.As(err, &asInterface), "interface targets would match the driver error itself")

	_, ok := errors.AsType[*bodyError](err)
	require.True(t, ok)
	require.NotContains(t, err.Error(), "secret")
}
