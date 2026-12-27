// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth"

	grpcconfig "github.com/altessa-s/go-atlas/config/grpc"
	tlsconfig "github.com/altessa-s/go-atlas/config/tls"
	corefactory "github.com/altessa-s/go-atlas/factory/core"
)

func TestConnectionAuthConfiguration(t *testing.T) {
	t.Parallel()
	authFn := auth.AuthFunc(func(context.Context, auth.Request) (any, error) { return "client", nil })
	for _, tc := range []struct {
		name string
		tls  *grpcconfig.TLS
	}{
		{name: "no TLS"},
		{name: "no client section", tls: &grpcconfig.TLS{}},
		{name: "certificate auth disabled", tls: &grpcconfig.TLS{Client: &tlsconfig.ClientAuth{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &grpcconfig.Config{TLS: tc.tls, Interceptors: &grpcconfig.Interceptors{Auth: &grpcconfig.AuthInterceptor{BaseInterceptor: enabled}}}
			_, err := New(cfg).UseConnectionAuth(authFn, nil).WithInterceptors().Build()
			require.ErrorIs(t, err, corefactory.ErrConfigRequired)
			require.ErrorContains(t, err, "tls.client.allowCertAuth")
		})
	}
	for _, tokenFirst := range []bool{true, false} {
		b := New(&grpcconfig.Config{})
		if tokenFirst {
			b.UseAuth(authFn, nil).UseConnectionAuth(authFn, nil)
		} else {
			b.UseConnectionAuth(authFn, nil).UseAuth(authFn, nil)
		}
		_, err := b.WithInterceptors().Build()
		require.ErrorIs(t, err, corefactory.ErrUnsupported)
	}
	config := &grpcconfig.Config{Interceptors: &grpcconfig.Interceptors{Auth: &grpcconfig.AuthInterceptor{}}}
	b := New(config).UseConnectionAuth(authFn, nil).WithInterceptors()
	require.NotContains(t, interceptorNames(b), auth.Name())
	_, err := b.Build()
	require.NoError(t, err)
}

func TestConnectionAuthDependencyOrder(t *testing.T) {
	t.Parallel()
	cfg := &grpcconfig.Config{Interceptors: &grpcconfig.Interceptors{
		Auth:      &grpcconfig.AuthInterceptor{BaseInterceptor: enabled},
		ErrStatus: &grpcconfig.ErrStatusInterceptor{BaseInterceptor: enabled},
		Recovery:  &grpcconfig.RecoveryInterceptor{BaseInterceptor: enabled},
	}}
	authFn := auth.AuthFunc(func(context.Context, auth.Request) (any, error) { return "client", nil })
	tokenOrder, err := New(cfg).UseAuth(authFn, nil).WithInterceptors().dependencyOrder()
	require.NoError(t, err)
	connectionOrder, err := New(cfg).UseConnectionAuth(authFn, nil).WithInterceptors().dependencyOrder()
	require.NoError(t, err)
	require.Contains(t, connectionOrder, auth.Name())
	require.Equal(t, tokenOrder, connectionOrder)
}
