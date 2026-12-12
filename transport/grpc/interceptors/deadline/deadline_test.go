// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package deadline_test

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/transport/grpc/interceptors"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/deadline"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	stdGrpc "google.golang.org/grpc"
)

const method = "/pkg.v1.Things/GetThing"

func TestServerInterceptor_RefusesACallWithoutDeadline(t *testing.T) {
	t.Parallel()

	called := false
	_, err := deadline.ServerUnaryInterceptor()(context.Background(), nil, &stdGrpc.UnaryServerInfo{FullMethod: method},
		func(context.Context, any) (any, error) { called = true; return nil, nil })

	require.False(t, called)
	require.ErrorIs(t, err, deadline.ErrMissingDeadline)
	ie, ok := errors.AsType[*interceptors.Error](err)
	require.True(t, ok)
	require.Equal(t, codes.InvalidArgument, ie.GRPCStatus().Code())
	require.Len(t, ie.GRPCStatus().Details(), 1)
	info, ok := ie.GRPCStatus().Details()[0].(*errdetails.ErrorInfo)
	require.True(t, ok)
	require.Equal(t, "INVALID_ARGUMENT", info.GetReason())
}

func TestServerInterceptor_PassesACallWithDeadline(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	want, _ := ctx.Deadline()

	var got time.Time
	_, err := deadline.ServerUnaryInterceptor()(ctx, nil, &stdGrpc.UnaryServerInfo{FullMethod: method},
		func(ctx context.Context, _ any) (any, error) { got, _ = ctx.Deadline(); return nil, nil })

	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestServerInterceptor_ExemptsHealthReflectionAndIgnoredMethods(t *testing.T) {
	t.Parallel()

	unary := deadline.ServerUnaryInterceptor(
		deadline.WithIgnoreMethods("/pkg.v1.Things/Watch"),
		deadline.WithIgnorePatterns(regexp.MustCompile(`^/pkg\.v1\.debug/`)),
	)
	for _, m := range []string{
		"/grpc.health.v1.Health/Check",
		"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo",
		"/grpc.reflection.v1alpha.ServerReflection/ServerReflectionInfo",
		"/pkg.v1.Things/Watch",
		"/pkg.v1.Debug/Dump",
	} {
		_, err := unary(context.Background(), nil, &stdGrpc.UnaryServerInfo{FullMethod: m},
			func(context.Context, any) (any, error) { return nil, nil })
		require.NoError(t, err, m)
	}
}

func TestServerInterceptor_LimitBoundsEveryCall(t *testing.T) {
	t.Parallel()

	const limit = 5 * time.Second
	unary := deadline.ServerUnaryInterceptor(deadline.WithLimit(limit))
	remaining := func(ctx context.Context) time.Duration {
		var left time.Duration
		_, err := unary(ctx, nil, &stdGrpc.UnaryServerInfo{FullMethod: method}, func(ctx context.Context, _ any) (any, error) {
			d, ok := ctx.Deadline()
			require.True(t, ok)
			left = time.Until(d)
			return nil, nil
		})
		require.NoError(t, err)
		return left
	}

	require.InDelta(t, limit, remaining(context.Background()), float64(time.Second), "no deadline")

	long, cancelLong := context.WithTimeout(context.Background(), time.Hour)
	defer cancelLong()
	require.InDelta(t, limit, remaining(long), float64(time.Second), "a later deadline")

	short, cancelShort := context.WithTimeout(context.Background(), time.Second)
	defer cancelShort()
	require.LessOrEqual(t, remaining(short), time.Second, "an earlier deadline")
}

func TestServerStreamInterceptor(t *testing.T) {
	t.Parallel()

	info := &stdGrpc.StreamServerInfo{FullMethod: method}
	err := deadline.ServerStreamInterceptor()(nil, &stream{ctx: context.Background()}, info,
		func(any, stdGrpc.ServerStream) error { return nil })
	require.ErrorIs(t, err, deadline.ErrMissingDeadline)
	st, ok := status.FromError(err)
	require.True(t, ok)
	require.Equal(t, codes.InvalidArgument, st.Code())

	err = deadline.ServerStreamInterceptor(deadline.WithLimit(time.Second))(nil, &stream{ctx: context.Background()}, info,
		func(_ any, s stdGrpc.ServerStream) error {
			_, ok := s.Context().Deadline()
			require.True(t, ok)
			return nil
		})
	require.NoError(t, err)
}

func TestServerInterceptor_Name(t *testing.T) {
	t.Parallel()

	require.Equal(t, "deadline", deadline.ServerInterceptor().Name())
	require.Equal(t, "deadline", deadline.Name())
}

type stream struct {
	stdGrpc.ServerStream
	ctx context.Context
}

func (s *stream) Context() context.Context { return s.ctx }
