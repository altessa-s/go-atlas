// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package client

import (
	"context"
	"testing"
	"uuid"

	"github.com/stretchr/testify/require"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

// keyedMessage returns a new message with a string request_id and a repeated string tags.
func keyedMessage(t *testing.T) *dynamicpb.Message {
	t.Helper()
	field := func(name string, number int32, label descriptorpb.FieldDescriptorProto_Label) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{Name: proto.String(name), Number: proto.Int32(number), JsonName: proto.String(name),
			Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(), Label: label.Enum()}
	}
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("keyed.proto"), Package: proto.String("keyed"), Syntax: proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Request"), Field: []*descriptorpb.FieldDescriptorProto{
			field("request_id", 1, descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL),
			field("tags", 2, descriptorpb.FieldDescriptorProto_LABEL_REPEATED),
		}}},
	}, nil)
	require.NoError(t, err)
	return dynamicpb.NewMessage(file.Messages().Get(0))
}

func sent(t *testing.T, field protoreflect.Name, req any) any {
	t.Helper()
	var got any
	err := newIdempotencyKeyInterceptor(field).ClientUnaryInterceptor()(context.Background(), "/keyed.S/M", req, nil, nil,
		func(_ context.Context, _ string, req, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			got = req
			return nil
		})
	require.NoError(t, err)
	return got
}

func TestIdempotencyKey_FillsAnEmptyKeyOnACopy(t *testing.T) {
	t.Parallel()

	req := keyedMessage(t)
	got, ok := sent(t, "request_id", req).(proto.Message)
	require.True(t, ok)

	key := got.ProtoReflect().Get(got.ProtoReflect().Descriptor().Fields().ByName("request_id")).String()
	_, err := uuid.Parse(key)
	require.NoError(t, err)
	require.False(t, req.Has(req.Descriptor().Fields().ByName("request_id")), "the caller's message stays unchanged")
}

func TestIdempotencyKey_LeavesOtherRequestsAlone(t *testing.T) {
	t.Parallel()

	withKey := keyedMessage(t)
	withKey.Set(withKey.Descriptor().Fields().ByName("request_id"), protoreflect.ValueOfString("given"))
	require.Same(t, withKey, sent(t, "request_id", withKey), "a key the caller set")

	plain := keyedMessage(t)
	require.Same(t, plain, sent(t, "idempotency_key", plain), "no such field")
	require.Same(t, plain, sent(t, "tags", plain), "a repeated field")
	require.Equal(t, "not a message", sent(t, "request_id", "not a message"))
}
