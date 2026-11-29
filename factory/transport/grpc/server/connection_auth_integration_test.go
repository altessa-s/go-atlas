// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory_test

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/factory/transport/grpc/server"
	"github.com/altessa-s/go-atlas/internal/testhelpers/mtlstest"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	coremtls "github.com/altessa-s/go-atlas/auth/mtls"
	grpcconfig "github.com/altessa-s/go-atlas/config/grpc"
	tlsconfig "github.com/altessa-s/go-atlas/config/tls"
	corefactory "github.com/altessa-s/go-atlas/factory/core"
	grpcmtls "github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth/mtls"
	grpcserver "github.com/altessa-s/go-atlas/transport/grpc/server"
	tlsproviders "github.com/altessa-s/go-tlsutils/providers"
)

func TestBuildConnectionAuthHandshake(t *testing.T) {
	t.Parallel()
	ca := mtlstest.NewCA(t)
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw}), 0o600))
	serverCert := ca.ServerCert(t, net.IPv4(127, 0, 0, 1))
	clientCert := ca.ClientCert(t, "spiffe://example.org/sa/client")
	for _, tc := range []struct {
		name       string
		connection bool
		methods    []string
		patterns   []string
		code       codes.Code
		wantChecks int32
		weakenTLS  bool
		dynamicTLS bool
		buildErr   error
	}{
		{name: "connection", connection: true, code: codes.OK, wantChecks: 1},
		{name: "token", code: codes.Unauthenticated},
		{name: "ignore method", connection: true, methods: []string{covMethod}, code: codes.OK},
		{name: "ignore pattern", connection: true, patterns: []string{`(?i)^/cov\.v1\.Echo/`}, code: codes.OK},
		{name: "server option disables client verification", connection: true, weakenTLS: true, buildErr: corefactory.ErrConfigRequired},
		{name: "TLS callback disables client verification", connection: true, dynamicTLS: true, buildErr: corefactory.ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &grpcconfig.Config{
				TLS: &grpcconfig.TLS{
					Server: &tlsconfig.Server{Provider: tlsconfig.ProviderTypeFile, MinTLSVersion: "1.3"},
					Client: &tlsconfig.ClientAuth{AllowCertAuth: true, CACerts: []string{caPath}},
				},
				Interceptors: &grpcconfig.Interceptors{Auth: &grpcconfig.AuthInterceptor{
					BaseInterceptor: grpcconfig.BaseInterceptor{
						EnableMixin: on.EnableMixin,
						InterceptorFilter: grpcconfig.InterceptorFilter{
							IgnoreMethods: tc.methods, IgnorePatterns: tc.patterns,
						},
					},
				}},
			}
			providers := &tlsproviders.Providers{}
			tlsConfig := &tls.Config{Certificates: []tls.Certificate{serverCert}, MinVersion: tls.VersionTLS13}
			if tc.dynamicTLS {
				tlsConfig.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
					return &tls.Config{
						Certificates: []tls.Certificate{serverCert},
						MinVersion:   tls.VersionTLS13,
						ClientAuth:   tls.NoClientCert,
					}, nil
				}
			}
			providers.Register(fakeTLSProvider{cfg: tlsConfig})
			validate, err := grpcmtls.AuthFunc(coremtls.WithTrustDomains("example.org"))
			require.NoError(t, err)
			var checks atomic.Int32
			authFn := auth.AuthFunc(func(ctx context.Context, req auth.Request) (any, error) {
				checks.Add(1)
				return validate(ctx, req)
			})
			listener := bufconn.Listen(1 << 20)
			t.Cleanup(func() { _ = listener.Close() })
			b := factory.New(cfg).UseTlsProviders(providers).
				UseServerOptions(grpcserver.WithListener(listener), grpcserver.WithStartupVerification(0))
			if tc.connection {
				b.UseConnectionAuth(authFn, nil)
			} else {
				b.UseAuth(authFn, nil)
			}
			if tc.weakenTLS {
				b.UseServerOptions(grpcserver.WithTLSConfig(&tls.Config{
					Certificates: []tls.Certificate{serverCert}, MinVersion: tls.VersionTLS13,
				}))
			}
			srv, err := b.WithInterceptors().Build()
			if tc.buildErr != nil {
				require.ErrorIs(t, err, tc.buildErr)
				return
			}
			require.NoError(t, err)
			srv.RegisterHandlers(&echoService{})
			require.NoError(t, srv.Start())
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
				defer cancel()
				require.NoError(t, srv.Shutdown(ctx))
			})
			conn, err := grpc.NewClient("passthrough:///bufnet",
				grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
				grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
					Certificates: []tls.Certificate{clientCert}, RootCAs: ca.Pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13,
				})),
			)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, conn.Close()) })
			got, err := echo(t.Context(), conn, "hello")
			require.Equal(t, tc.code, status.Code(err))
			if tc.code == codes.OK {
				require.Equal(t, "hello", got)
			}
			require.Equal(t, tc.wantChecks, checks.Load())
		})
	}
}
