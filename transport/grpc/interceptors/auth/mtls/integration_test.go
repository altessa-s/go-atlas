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
	"github.com/altessa-s/go-atlas/internal/testhelpers/mtlstest"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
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
		p, _ := principal.FromContext(ctx)
		return wrapperspb.String(p.Subject), nil
	}
	if interceptor == nil {
		return h(ctx, nil)
	}
	return interceptor(ctx, new(emptypb.Empty), &grpc.UnaryServerInfo{FullMethod: "/e2e.Echo/Whoami"}, h)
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
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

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
		Methods:     []grpc.MethodDesc{{MethodName: "Whoami", Handler: whoamiHandler}},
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
			conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
				Certificates: []tls.Certificate{tc.cert},
				RootCAs:      ca.Pool,
				MinVersion:   tls.VersionTLS13,
			})))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, conn.Close()) })

			var reply wrapperspb.StringValue
			err = conn.Invoke(t.Context(), "/e2e.Echo/Whoami", &emptypb.Empty{}, &reply)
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
