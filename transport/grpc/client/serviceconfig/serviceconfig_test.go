// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package serviceconfig_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/transport/grpc/client/serviceconfig"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"

	_ "google.golang.org/grpc/health/grpc_health_v1"
)

// things declares a service with reads, a protected and an unprotected mutation, a mutation protected by a natural
// key and a streaming read.
func things(t *testing.T) []protoreflect.ServiceDescriptor {
	t.Helper()
	str := descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()
	field := func(name string, number int32) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{Name: proto.String(name), Number: proto.Int32(number), Type: str,
			Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), JsonName: proto.String(name)}
	}
	message := func(name string, fields ...*descriptorpb.FieldDescriptorProto) *descriptorpb.DescriptorProto {
		return &descriptorpb.DescriptorProto{Name: proto.String(name), Field: fields}
	}
	method := func(name, input string, stream bool) *descriptorpb.MethodDescriptorProto {
		return &descriptorpb.MethodDescriptorProto{Name: proto.String(name), InputType: proto.String(".pkg.v1." + input),
			OutputType: proto.String(".pkg.v1.Thing"), ServerStreaming: proto.Bool(stream)}
	}
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("pkg/v1/things.proto"), Package: proto.String("pkg.v1"), Syntax: proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			message("Thing", field("name", 1)),
			message("ByName", field("name", 1)),
			message("Keyed", field("name", 1), field("request_id", 2)),
		},
		Service: []*descriptorpb.ServiceDescriptorProto{{
			Name: proto.String("Things"),
			Method: []*descriptorpb.MethodDescriptorProto{
				method("GetThing", "ByName", false),
				method("ListThings", "ByName", false),
				method("CreateThing", "Keyed", false),
				method("UpdateThing", "ByName", false),
				method("ClaimThing", "ByName", false),
				method("WatchThings", "ByName", true),
			},
		}},
	}, nil)
	require.NoError(t, err)
	return []protoreflect.ServiceDescriptor{file.Services().Get(0)}
}

func TestRetryable(t *testing.T) {
	t.Parallel()

	names := func(ms []protoreflect.MethodDescriptor) []string {
		out := make([]string, 0, len(ms))
		for _, m := range ms {
			out = append(out, string(m.Name()))
		}
		return out
	}
	require.Equal(t, []string{"CreateThing", "GetThing", "ListThings"}, names(serviceconfig.Retryable(things(t))))
	require.Equal(t, []string{"ClaimThing", "CreateThing", "GetThing", "ListThings"},
		names(serviceconfig.Retryable(things(t), serviceconfig.WithNaturalKeyMethods("pkg.v1.Things.ClaimThing"))))
	require.Equal(t, []string{"GetThing", "ListThings"},
		names(serviceconfig.Retryable(things(t), serviceconfig.WithIdempotencyKeyField("idempotency_key"))))
}

func TestBuildMarshalParseCheck(t *testing.T) {
	t.Parallel()

	data, err := serviceconfig.Marshal(serviceconfig.Build(things(t)))
	require.NoError(t, err)
	require.JSONEq(t, `{
	  "loadBalancingConfig": [{"round_robin": {}}],
	  "methodConfig": [{
	    "name": [
	      {"service": "pkg.v1.Things", "method": "CreateThing"},
	      {"service": "pkg.v1.Things", "method": "GetThing"},
	      {"service": "pkg.v1.Things", "method": "ListThings"}
	    ],
	    "retryPolicy": {
	      "maxAttempts": 3,
	      "initialBackoff": "0.100000000s",
	      "maxBackoff": "1.000000000s",
	      "backoffMultiplier": 2,
	      "retryableStatusCodes": ["UNAVAILABLE"]
	    }
	  }],
	  "retryThrottling": {"maxTokens": 10, "tokenRatio": 0.1}
	}`, string(data))

	cfg, err := serviceconfig.Parse(data)
	require.NoError(t, err)
	require.NoError(t, serviceconfig.Check(cfg, things(t)))
}

func TestCheckReportsDepartures(t *testing.T) {
	t.Parallel()

	cfg := serviceconfig.Build(things(t))
	cfg.RetryThrottling = nil
	cfg.MethodConfig[0].RetryPolicy.RetryableStatusCodes = []string{"UNAVAILABLE", "DEADLINE_EXCEEDED"}
	cfg.MethodConfig[0].Name = append(cfg.MethodConfig[0].Name[1:],
		serviceconfig.Name{Service: "pkg.v1.Things", Method: "UpdateThing"},
		serviceconfig.Name{Service: "pkg.v1.Things", Method: "WatchThings"},
		serviceconfig.Name{Service: "pkg.v1.Things", Method: "DeleteThing"},
		serviceconfig.Name{Service: "pkg.v1.Things"},
	)

	err := serviceconfig.Check(cfg, things(t))
	require.ErrorContains(t, err, "retryThrottling must be")
	require.ErrorContains(t, err, "retry policy of")
	require.ErrorContains(t, err, "names pkg.v1.Things.UpdateThing, which is neither a read nor protected by request_id")
	require.ErrorContains(t, err, "names pkg.v1.Things.WatchThings")
	require.ErrorContains(t, err, "unknown method pkg.v1.Things.DeleteThing")
	require.ErrorContains(t, err, `whole service "pkg.v1.Things"`)
	require.ErrorContains(t, err, "retryable method pkg.v1.Things.CreateThing has no retry policy")
}

func TestParseRejectsMalformedJSON(t *testing.T) {
	t.Parallel()

	_, err := serviceconfig.Parse([]byte(`{"methodConfig": [`))
	require.Error(t, err)
}

func TestRegisteredServices(t *testing.T) {
	t.Parallel()

	services := serviceconfig.RegisteredServices("grpc.health.v1.")
	require.Len(t, services, 1)
	require.Equal(t, protoreflect.FullName("grpc.health.v1.Health"), services[0].FullName())
	require.Empty(t, serviceconfig.RegisteredServices("no.such.package."))
}
