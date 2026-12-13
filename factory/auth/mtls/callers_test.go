// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory_test

import (
	"crypto/x509"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/auth/principal"
	"github.com/altessa-s/go-atlas/auth/scope"
	"github.com/altessa-s/go-atlas/auth/spiffe"
	"github.com/altessa-s/go-atlas/factory/auth/mtls"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
	coremtls "github.com/altessa-s/go-atlas/auth/mtls"
	authconfig "github.com/altessa-s/go-atlas/config/auth"
)

func invoiceScopes() *scope.Registry {
	reg := scope.NewRegistry()
	reg.Register("/invoices.v1.Invoices/Get", "invoices:read")
	reg.Register("/invoices.v1.Invoices/Create", "invoices:write")
	reg.Freeze()
	return reg
}

func TestCallerOptionsNameTheCaller(t *testing.T) {
	t.Parallel()

	opts, err := factory.New(&authconfig.MTLS{TrustDomains: []string{"example.org"}}).CallerOptions(
		[]authconfig.Caller{{Name: "billing", SpiffeID: "spiffe://example.org/ns/apps/sa/billing", Scopes: []string{"invoices:read"}}},
		invoiceScopes(),
	)
	require.NoError(t, err)
	authenticator, err := coremtls.NewAuthenticator(opts...)
	require.NoError(t, err)

	got, err := authenticator.Authenticate(t.Context(), cert(t, "spiffe://example.org/ns/apps/sa/billing", time.Now().Add(time.Hour)))
	require.NoError(t, err)
	caller, ok := got.(principal.Principal)
	require.True(t, ok)
	require.Equal(t, "billing", caller.Subject)
	require.Equal(t, []string{"invoices:read"}, caller.Scopes)

	caller.Scopes[0] = "invoices:write"
	again, err := authenticator.Authenticate(t.Context(), cert(t, "spiffe://example.org/ns/apps/sa/billing", time.Now().Add(time.Hour)))
	require.NoError(t, err)
	require.Equal(t, []string{"invoices:read"}, again.(principal.Principal).Scopes, "a principal must not share the table's grants")

	_, err = authenticator.Authenticate(t.Context(), cert(t, "spiffe://example.org/ns/apps/sa/audit", time.Now().Add(time.Hour)))
	require.ErrorIs(t, err, factory.ErrUnknownCaller)

	two := cert(t, "spiffe://example.org/ns/apps/sa/billing", time.Now().Add(time.Hour))
	other, err := url.Parse("spiffe://example.org/ns/apps/sa/audit")
	require.NoError(t, err)
	two.URIs = append(two.URIs, other)
	_, err = authenticator.Authenticate(t.Context(), two)
	require.ErrorIs(t, err, spiffe.ErrMultipleURIs)

	_, err = authenticator.Authenticate(t.Context(), &x509.Certificate{NotAfter: time.Now().Add(time.Hour)})
	require.ErrorIs(t, err, spiffe.ErrNoSVID)
}

func TestCallerOptionsRefuseABadTable(t *testing.T) {
	t.Parallel()

	policy := &authconfig.MTLS{TrustDomains: []string{"example.org"}}
	_, err := factory.New(policy).CallerOptions(
		[]authconfig.Caller{{Name: "billing", SpiffeID: "spiffe://example.org/billing", Scopes: []string{"invoices:reed"}}},
		invoiceScopes(),
	)
	require.ErrorIs(t, err, coreerrs.ErrInvalidArgument)
	require.ErrorContains(t, err, `"invoices:reed"`)

	_, err = factory.New(policy).CallerOptions([]authconfig.Caller{{Name: "billing", SpiffeID: "billing"}}, invoiceScopes())
	require.ErrorIs(t, err, spiffe.ErrInvalidID)

	_, err = factory.New(policy).CallerOptions(nil, nil)
	require.ErrorIs(t, err, coreerrs.ErrInvalidArgument)

	_, err = factory.New(&authconfig.MTLS{}).CallerOptions(nil, invoiceScopes())
	require.ErrorIs(t, err, coremtls.ErrNoTrustDomainPolicy)
}
