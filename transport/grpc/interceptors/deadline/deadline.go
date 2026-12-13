// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package deadline

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/altessa-s/go-atlas/transport/grpc/interceptors"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/errstatus"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	stdGrpc "google.golang.org/grpc"
)

const interceptorName = "deadline"

// Name returns the interceptor name used for dependency resolution and chain ordering.
func Name() string { return interceptorName }

// ID is a lightweight [interceptors.Interceptor] reference for this package,
// suitable for passing to exclusion lists.
var ID = interceptors.Ref(interceptorName)

// ErrMissingDeadline is the cause of the InvalidArgument status a call without
// a deadline receives when the interceptor has no limit.
var ErrMissingDeadline = errors.New("the call carries no deadline")

// refusal is the status of a call without a deadline. Its ErrorInfo carries
// the canonical reason; the errstatus finalizer adds the domain.
var refusal = func() *status.Status {
	st, err := status.New(codes.InvalidArgument, ErrMissingDeadline.Error()).WithDetails(&errdetails.ErrorInfo{Reason: "INVALID_ARGUMENT"})
	if err != nil {
		panic(err)
	}
	return st
}()

// exemptPrefixes are the services whose calls pass unchecked: probes and
// tools call health and reflection without a deadline.
var exemptPrefixes = []string{
	"/grpc.health.v1.Health/",
	"/grpc.reflection.v1.ServerReflection/",
	"/grpc.reflection.v1alpha.ServerReflection/",
}

// ServerInterceptor returns an interceptor that enforces the deadline of
// incoming calls. Without [WithLimit] it refuses a call that carries no
// deadline with InvalidArgument, so no handler runs without a bound. With a
// limit it bounds every call: a call without a deadline, or with a later one,
// runs with a deadline the limit away.
func ServerInterceptor(opt ...Option) interceptors.ServerInterceptor {
	opts := newOptions(opt...)

	return &interceptor{
		BaseInterceptor: interceptors.NewBaseInterceptorWithFilter(
			interceptorName,
			opts.ignoreMethods,
			opts.ignorePatterns,
			opts.logger,
		),
		limit: opts.limit,
	}
}

// ServerUnaryInterceptor returns the unary form of [ServerInterceptor].
func ServerUnaryInterceptor(opt ...Option) stdGrpc.UnaryServerInterceptor {
	return ServerInterceptor(opt...).ServerUnaryInterceptor()
}

// ServerStreamInterceptor returns the streaming form of [ServerInterceptor].
func ServerStreamInterceptor(opt ...Option) stdGrpc.StreamServerInterceptor {
	return ServerInterceptor(opt...).ServerStreamInterceptor()
}

var _ interceptors.ServerInterceptor = (*interceptor)(nil)

type interceptor struct {
	interceptors.BaseInterceptor
	limit time.Duration
}

// Dependencies places the interceptor inside errstatus, whose finalizer adds the
// domain to the ErrorInfo of the refusal.
func (i *interceptor) Dependencies() []string {
	return []string{errstatus.Name()}
}

func (i *interceptor) ServerUnaryInterceptor() stdGrpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *stdGrpc.UnaryServerInfo, handler stdGrpc.UnaryHandler) (any, error) {
		if i.exempt(info.FullMethod) {
			return handler(ctx, req)
		}
		ctx, cancel, err := i.bound(ctx)
		if err != nil {
			return nil, err
		}
		defer cancel()
		return handler(ctx, req)
	}
}

func (i *interceptor) ServerStreamInterceptor() stdGrpc.StreamServerInterceptor {
	return func(srv any, stream stdGrpc.ServerStream, info *stdGrpc.StreamServerInfo, handler stdGrpc.StreamHandler) error {
		if i.exempt(info.FullMethod) {
			return handler(srv, stream)
		}
		ctx, cancel, err := i.bound(stream.Context())
		if err != nil {
			return err
		}
		defer cancel()
		if ctx != stream.Context() {
			stream = interceptors.NewServerWrappedStream(ctx, stream, nil)
		}
		return handler(srv, stream)
	}
}

// bound returns the context the handler runs with, or the refusal of a call
// without a deadline.
func (i *interceptor) bound(ctx context.Context) (context.Context, context.CancelFunc, error) {
	deadline, ok := ctx.Deadline()
	if i.limit > 0 {
		if ok && time.Until(deadline) <= i.limit {
			return ctx, func() {}, nil
		}
		bounded, cancel := context.WithTimeout(ctx, i.limit)
		return bounded, cancel, nil
	}
	if !ok {
		return nil, nil, interceptors.NewError(refusal, ErrMissingDeadline)
	}
	return ctx, func() {}, nil
}

func (i *interceptor) exempt(method string) bool {
	for _, prefix := range exemptPrefixes {
		if strings.HasPrefix(method, prefix) {
			return true
		}
	}
	return i.ShouldIgnore(method)
}
