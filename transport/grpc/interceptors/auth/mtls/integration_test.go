// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package mtls_test

import (
	"context"
	"crypto/tls"
	"net"
	"testing"

	"github.com/stretchr/testify/require"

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

// whoamiHandler is the hand-rolled service method: it echoes the principal that
// the auth interceptor installed in the context, so the client can assert the
// peer certificate produced the expected identity end to end.
func whoamiHandler(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	if err := dec(new(emptypb.Empty)); err != nil {
		return nil, err
	}
	h := func(ctx context.Context, _ any) (any, error) {
		creds, _ := authgrpc.CredentialsFromContext(ctx)
		id, _ := creds.Data.(spiffe.ID)
		return wrapperspb.String(id.String()), nil
	}
	if interceptor == nil {
		return h(ctx, nil)
	}
	return interceptor(ctx, new(emptypb.Empty), &grpc.UnaryServerInfo{FullMethod: "/e2e.Echo/Whoami"}, h)
}

var echoDesc = grpc.ServiceDesc{
	ServiceName: "e2e.Echo",
	HandlerType: (*any)(nil),
	Methods:     []grpc.MethodDesc{{MethodName: "Whoami", Handler: whoamiHandler}},
}

// TestAuthFuncRealHandshake drives AuthFunc over a genuine mutual-TLS gRPC
// handshake: a real server requires and verifies the client certificate, so the
// peer's VerifiedChains are populated by the gRPC TLS transport itself (not
// synthesized). The interceptor derives the principal from that verified
// certificate without bearer metadata, and the handler echoes the SPIFFE
// identity in the client certificate's URI SAN.
func TestAuthFuncRealHandshake(t *testing.T) {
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
	srv.RegisterService(&echoDesc, nil)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///mtls-test",
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			Certificates: []tls.Certificate{clientCert},
			RootCAs:      ca.Pool,
			ServerName:   "127.0.0.1",
			MinVersion:   tls.VersionTLS13,
		})),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return ln.DialContext(ctx) }),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	var reply wrapperspb.StringValue
	err = conn.Invoke(t.Context(), "/e2e.Echo/Whoami", &emptypb.Empty{}, &reply)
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
