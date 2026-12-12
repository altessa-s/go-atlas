// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package client_test

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/transport/grpc/client"
	"github.com/altessa-s/go-atlas/transport/grpc/client/serviceconfig"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// failingBackend answers each call with the codes in order, then with success.
type failingBackend struct {
	grpc_testing.UnimplementedTestServiceServer
	codes []codes.Code
	calls atomic.Int32
}

func (b *failingBackend) UnaryCall(context.Context, *grpc_testing.SimpleRequest) (*grpc_testing.SimpleResponse, error) {
	n := int(b.calls.Add(1))
	if n <= len(b.codes) {
		return nil, status.Error(b.codes[n-1], "planned failure")
	}
	return &grpc_testing.SimpleResponse{}, nil
}

func (b *failingBackend) EmptyCall(context.Context, *grpc_testing.Empty) (*grpc_testing.Empty, error) {
	b.calls.Add(1)
	return nil, status.Error(codes.Unavailable, "always unavailable")
}

func dialFailing(t *testing.T, backend *failingBackend, opts ...client.Option) grpc_testing.TestServiceClient {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	grpc_testing.RegisterTestServiceServer(srv, backend)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	opts = append(opts, client.WithInsecure(), client.WithoutHealthCheck(),
		client.WithDialOptions(grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) })))
	c, err := client.New(t.Context(), "passthrough:///bufnet", opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	conn, err := c.GetConnection(t.Context())
	require.NoError(t, err)
	return grpc_testing.NewTestServiceClient(conn)
}

// unaryCallOnly is the owner's config: UnaryCall is retryable, EmptyCall is not.
func unaryCallOnly(t *testing.T) string {
	t.Helper()
	cfg := serviceconfig.Build([]protoreflect.ServiceDescriptor{grpc_testing.File_grpc_testing_test_proto.Services().ByName("TestService")},
		serviceconfig.WithNaturalKeyMethods("grpc.testing.TestService.UnaryCall"))
	data, err := serviceconfig.Marshal(cfg)
	require.NoError(t, err)
	return string(data)
}

func TestWithServiceConfig_RetriesNamedMethodsOnUnavailableOnly(t *testing.T) {
	t.Parallel()

	t.Run("unavailable twice, then success", func(t *testing.T) {
		t.Parallel()
		backend := &failingBackend{codes: []codes.Code{codes.Unavailable, codes.Unavailable}}
		_, err := dialFailing(t, backend, client.WithServiceConfig(unaryCallOnly(t))).UnaryCall(t.Context(), &grpc_testing.SimpleRequest{})
		require.NoError(t, err)
		require.EqualValues(t, 3, backend.calls.Load())
	})
	t.Run("deadline exceeded is not retried", func(t *testing.T) {
		t.Parallel()
		backend := &failingBackend{codes: []codes.Code{codes.DeadlineExceeded}}
		_, err := dialFailing(t, backend, client.WithServiceConfig(unaryCallOnly(t))).UnaryCall(t.Context(), &grpc_testing.SimpleRequest{})
		require.Equal(t, codes.DeadlineExceeded, status.Code(err))
		require.EqualValues(t, 1, backend.calls.Load())
	})
	t.Run("a method the config does not name is not retried", func(t *testing.T) {
		t.Parallel()
		backend := &failingBackend{}
		_, err := dialFailing(t, backend, client.WithServiceConfig(unaryCallOnly(t))).EmptyCall(t.Context(), &grpc_testing.Empty{})
		require.Equal(t, codes.Unavailable, status.Code(err))
		require.EqualValues(t, 1, backend.calls.Load())
	})
	t.Run("three attempts at most", func(t *testing.T) {
		t.Parallel()
		backend := &failingBackend{codes: []codes.Code{codes.Unavailable, codes.Unavailable, codes.Unavailable, codes.Unavailable}}
		_, err := dialFailing(t, backend, client.WithServiceConfig(unaryCallOnly(t))).UnaryCall(t.Context(), &grpc_testing.SimpleRequest{})
		require.Equal(t, codes.Unavailable, status.Code(err))
		require.EqualValues(t, 3, backend.calls.Load())
	})
}

func TestWithServiceConfig_Rejects(t *testing.T) {
	t.Parallel()

	_, err := client.New(t.Context(), "passthrough:///x", client.WithInsecure(), client.WithServiceConfig(`{"methodConfig": [`))
	require.ErrorContains(t, err, "decode service config")

	_, err = client.New(t.Context(), "passthrough:///x", client.WithInsecure(), client.WithRetry(), client.WithServiceConfig(unaryCallOnly(t)))
	require.ErrorContains(t, err, "WithRetry and WithServiceConfig")
}

func TestWithCallPolicy_RetriesTheOwnersMethods(t *testing.T) {
	t.Parallel()

	backend := &failingBackend{codes: []codes.Code{codes.Unavailable}}
	_, err := dialFailing(t, backend, client.WithCallPolicy(unaryCallOnly(t))).UnaryCall(t.Context(), &grpc_testing.SimpleRequest{})
	require.NoError(t, err)
	require.EqualValues(t, 2, backend.calls.Load())
}
