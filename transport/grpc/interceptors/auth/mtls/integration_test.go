// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package mtls_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/auth/principal"
	"github.com/altessa-s/go-atlas/auth/spiffe"
	"github.com/altessa-s/go-atlas/internal/testhelpers/mtlstest"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth/mtls"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	coremtls "github.com/altessa-s/go-atlas/auth/mtls"
	authgrpc "github.com/altessa-s/go-atlas/transport/grpc/interceptors/auth"
)

// whoamiHandler echoes the authenticated subject installed in the context.
func whoamiHandler(subject func(context.Context) string) func(any, context.Context, func(any) error, grpc.UnaryServerInterceptor) (any, error) {
	return func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		if err := dec(new(emptypb.Empty)); err != nil {
			return nil, err
		}
		h := func(ctx context.Context, _ any) (any, error) {
			return wrapperspb.String(subject(ctx)), nil
		}
		if interceptor == nil {
			return h(ctx, nil)
		}
		return interceptor(ctx, new(emptypb.Empty), &grpc.UnaryServerInfo{FullMethod: "/e2e.Echo/Whoami"}, h)
	}
}

// TestAuthFuncRealHandshake drives AuthFunc over a genuine mutual-TLS gRPC
// handshake: a real server requires and verifies the client certificate, so the
// peer's VerifiedChains are populated by the gRPC TLS transport itself (not
// synthesized). The interceptor derives the principal from that verified
// certificate and the handler echoes it back, asserting the SPIFFE identity in
// the client certificate's URI SAN reaches application code.
func TestAuthFuncRealHandshake(t *testing.T) {
	t.Parallel()
	ca := mtlstest.NewCA(t)
	serverCert := ca.ServerCert(t, net.IPv4(127, 0, 0, 1))
	spiffeID := "spiffe://example.org/ns/default/sa/billing"
	clientCert := ca.ClientCert(t, spiffeID)
	revokedCert := ca.ClientCert(t, "spiffe://example.org/sa/revoked")
	validate := coremtls.NewRevocationList(revokedCert.Leaf.SerialNumber.String()).Validator()
	ln := bufconn.Listen(65536)

	var checks atomic.Int32
	authFn := mustAuthFunc(t,
		coremtls.WithTrustDomains("example.org"),
		coremtls.WithIdentity(coremtls.PrincipalIdentity),
		coremtls.WithValidator(func(ctx context.Context, cert *x509.Certificate) error {
			checks.Add(1)
			return validate(ctx, cert)
		}),
	)
	authInterceptor := authgrpc.ServerInterceptor(authgrpc.WithAuthFn(authFn), authgrpc.WithConnectionAuth())

	var watchCalls atomic.Int32
	echoDesc := grpc.ServiceDesc{
		ServiceName: "e2e.Echo",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{{MethodName: "Whoami", Handler: whoamiHandler(func(ctx context.Context) string {
			p, _ := principal.FromContext(ctx)
			return p.Subject
		})}},
		Streams: []grpc.StreamDesc{{
			StreamName:    "Watch",
			ServerStreams: true,
			Handler: func(_ any, stream grpc.ServerStream) error {
				watchCalls.Add(1)
				if err := stream.RecvMsg(new(emptypb.Empty)); err != nil {
					return err
				}
				p, _ := principal.FromContext(stream.Context())
				for range 2 {
					if err := stream.SendMsg(wrapperspb.String(p.Subject)); err != nil {
						return err
					}
				}
				return nil
			},
		}},
	}
	srv := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(&tls.Config{
			Certificates: []tls.Certificate{serverCert},
			ClientCAs:    ca.Pool,
			ClientAuth:   tls.RequireAndVerifyClientCert,
			MinVersion:   tls.VersionTLS13,
		})),
		grpc.ChainUnaryInterceptor(authInterceptor.ServerUnaryInterceptor()),
		grpc.ChainStreamInterceptor(authInterceptor.ServerStreamInterceptor()),
	)
	srv.RegisterService(&echoDesc, nil)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	for _, tc := range []struct {
		name string
		cert tls.Certificate
		code codes.Code
	}{
		{name: "accepted", cert: clientCert, code: codes.OK},
		{name: "rejected by validator", cert: revokedCert, code: codes.Unauthenticated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := dialMutualTLS(t, ln, ca.Pool, tc.cert)

			var reply wrapperspb.StringValue
			err := conn.Invoke(t.Context(), "/e2e.Echo/Whoami", &emptypb.Empty{}, &reply)
			require.Equal(t, tc.code, status.Code(err))
			if tc.code == codes.OK {
				require.Equal(t, spiffeID, reply.GetValue())
			}

			stream, err := conn.NewStream(t.Context(), &echoDesc.Streams[0], "/e2e.Echo/Watch")
			require.NoError(t, err)
			err = stream.SendMsg(&emptypb.Empty{})
			if tc.code != codes.OK {
				// The server can reject the stream before SendMsg completes.
				if err != nil {
					require.ErrorIs(t, err, io.EOF)
				}
				require.NoError(t, stream.CloseSend())
				require.Equal(t, tc.code, status.Code(stream.RecvMsg(&reply)))
				return
			}
			require.NoError(t, err)
			require.NoError(t, stream.CloseSend())
			for range 2 {
				require.NoError(t, stream.RecvMsg(&reply))
				require.Equal(t, spiffeID, reply.GetValue())
			}
			require.ErrorIs(t, stream.RecvMsg(&reply), io.EOF)
		})
	}
	t.Cleanup(func() {
		require.Equal(t, int32(4), checks.Load())
		require.Equal(t, int32(1), watchCalls.Load(), "only the accepted client reached Watch")
	})
}

// TestPeerCredentialRealHandshake drives AuthFunc over a genuine mutual-TLS gRPC
// handshake: a real server requires and verifies the client certificate, so the
// peer's VerifiedChains are populated by the gRPC TLS transport itself (not
// synthesized). The interceptor derives the principal from that verified
// certificate without bearer metadata, and the handler echoes the SPIFFE
// identity in the client certificate's URI SAN.
func TestPeerCredentialRealHandshake(t *testing.T) {
	t.Parallel()
	ca := mtlstest.NewCA(t)
	serverCert := ca.ServerCert(t, net.IPv4(127, 0, 0, 1))
	spiffeID := "spiffe://example.org/ns/default/sa/billing"
	clientCert := ca.ClientCert(t, spiffeID)

	ln := bufconn.Listen(65536)

	authFn := mustAuthFunc(t, coremtls.WithTrustDomains("example.org"))
	authInterceptor := authgrpc.ServerInterceptor(
		authgrpc.WithTokenExtractor(mtls.PeerCredential()),
		authgrpc.WithAuthFn(authFn),
	).ServerUnaryInterceptor()

	srv := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(&tls.Config{
			Certificates: []tls.Certificate{serverCert},
			ClientCAs:    ca.Pool,
			ClientAuth:   tls.RequireAndVerifyClientCert,
			MinVersion:   tls.VersionTLS13,
		})),
		grpc.ChainUnaryInterceptor(authInterceptor),
	)
	srv.RegisterService(&grpc.ServiceDesc{
		ServiceName: "e2e.Echo",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{{MethodName: "Whoami", Handler: whoamiHandler(func(ctx context.Context) string {
			creds, _ := authgrpc.CredentialsFromContext(ctx)
			id, _ := creds.Data.(spiffe.ID)
			return id.String()
		})}},
	}, nil)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	conn := dialMutualTLS(t, ln, ca.Pool, clientCert)

	var reply wrapperspb.StringValue
	err := conn.Invoke(t.Context(), "/e2e.Echo/Whoami", &emptypb.Empty{}, &reply)
	require.NoError(t, err)
	require.Equal(t, spiffeID, reply.GetValue()) // peer cert → spiffe.ID principal, end to end
}

func TestPeerCredentialInterceptorRejectsUnverifiedPeer(t *testing.T) {
	t.Parallel()
	ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{}})
	authInterceptor := authgrpc.ServerInterceptor(
		authgrpc.WithTokenExtractor(mtls.PeerCredential()),
		authgrpc.WithAuthFn(authgrpc.AuthFunc(func(context.Context, authgrpc.Request) (any, error) {
			t.Fatal("AuthFunc called for a peer without a verified certificate")
			return nil, nil
		})),
	).ServerUnaryInterceptor()

	_, err := authInterceptor(ctx, &emptypb.Empty{}, &grpc.UnaryServerInfo{FullMethod: "/e2e.Echo/Whoami"},
		func(context.Context, any) (any, error) {
			t.Fatal("handler called for a peer without a verified certificate")
			return nil, nil
		})
	require.Equal(t, codes.Unauthenticated, status.Code(err))
}

func dialMutualTLS(t testing.TB, ln *bufconn.Listener, roots *x509.CertPool, cert tls.Certificate) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient("passthrough:///mtls-test",
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			Certificates: []tls.Certificate{cert},
			RootCAs:      roots,
			ServerName:   "127.0.0.1",
			MinVersion:   tls.VersionTLS13,
		})),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return ln.DialContext(ctx) }),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	return conn
}
