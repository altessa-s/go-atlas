// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package client

import (
	"context"
	"uuid"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// idempotencyKeyInterceptor fills an empty idempotency key of a unary request
// before the first attempt; gRPC then resends the same message on a retry.
type idempotencyKeyInterceptor struct {
	field protoreflect.Name
}

func newIdempotencyKeyInterceptor(field protoreflect.Name) *idempotencyKeyInterceptor {
	return &idempotencyKeyInterceptor{field: field}
}

// Name returns the interceptor name used for chain ordering.
func (i *idempotencyKeyInterceptor) Name() string { return "idempotencykey" }

// ClientUnaryInterceptor sends a copy of a request whose key field is empty with
// a new UUID in it.
func (i *idempotencyKeyInterceptor) ClientUnaryInterceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		return invoker(ctx, method, i.keyed(req), reply, cc, opts...)
	}
}

// keyed returns req, or a copy of it with a new key when its key field exists,
// holds a singular string and is empty.
func (i *idempotencyKeyInterceptor) keyed(req any) any {
	msg, ok := req.(proto.Message)
	if !ok {
		return req
	}
	m := msg.ProtoReflect()
	field := m.Descriptor().Fields().ByName(i.field)
	if field == nil || field.Kind() != protoreflect.StringKind || field.IsList() || field.IsMap() || m.Get(field).String() != "" {
		return req
	}
	keyed := proto.Clone(msg)
	keyed.ProtoReflect().Set(field, protoreflect.ValueOfString(uuid.NewV4().String()))
	return keyed
}
