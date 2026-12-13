// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package mtls_test

import (
	"crypto/x509"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/auth/principal"
	"github.com/altessa-s/go-atlas/auth/scope"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth/mtls"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
	coremtls "github.com/altessa-s/go-atlas/auth/mtls"
	authgrpc "github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth"
)

func TestCallerAuthEnforcesTheCallersGrants(t *testing.T) {
	t.Parallel()

	reg := scope.NewRegistry()
	reg.Register("/invoices.v1.Invoices/Get", "invoices:read")
	reg.Register("/invoices.v1.Invoices/Create", "invoices:write")
	reg.Freeze()
	identity := func(*x509.Certificate) (any, error) {
		return principal.Principal{Subject: "billing", Scopes: []string{"invoices:read"}}, nil
	}
	authenticate, authorize, err := mtls.CallerAuth(reg, coremtls.WithTrustDomains("example.org"), coremtls.WithIdentity(identity))
	require.NoError(t, err)

	caller, err := authenticate(ctxWithVerifiedCert(t.Context(), spiffeCert(t, "spiffe://example.org/ns/apps/sa/billing")), authgrpc.Request{})
	require.NoError(t, err)
	require.Equal(t, "billing", caller.(principal.Principal).Subject)

	_, err = authenticate(t.Context(), authgrpc.Request{})
	require.Equal(t, codes.Unauthenticated, status.Code(err))

	for method, want := range map[string]codes.Code{
		"/invoices.v1.Invoices/Get":    codes.OK,
		"/invoices.v1.Invoices/Create": codes.PermissionDenied,
		"/unregistered.Service/Method": codes.PermissionDenied,
	} {
		cred := authgrpc.Credentials{Data: caller}
		cred.FullyMethodName = method
		_, err := authorize.ClientAuth(t.Context(), cred)
		require.Equal(t, want, status.Code(err), method)
	}
}

func TestCallerAuthRequiresARegistryAndATrustDecision(t *testing.T) {
	t.Parallel()

	_, _, err := mtls.CallerAuth(nil, coremtls.WithTrustDomains("example.org"))
	require.ErrorIs(t, err, coreerrs.ErrInvalidArgument)

	_, _, err = mtls.CallerAuth(scope.NewRegistry())
	require.ErrorIs(t, err, coremtls.ErrNoTrustDomainPolicy)
}
