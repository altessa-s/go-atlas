// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package bufhelpers

import (
	"math"
	"testing"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-aip/fieldmask/update"

	"github.com/altessa-s/go-atlas/internal/transport/updatevalidation"

	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

func TestValidateUpdateSignedZero(t *testing.T) {
	t.Parallel()

	md := signedZeroDescriptor(t)
	spec, err := update.NewSpec(dynamicpb.NewMessage(md))
	require.NoError(t, err)
	validator, err := newValidator()
	require.NoError(t, err)

	for _, name := range []protoreflect.Name{"double_value", "float_value"} {
		t.Run(string(name), func(t *testing.T) {
			t.Parallel()
			fd := md.Fields().ByName(name)
			require.False(t, fd.HasPresence())
			for _, tc := range []struct {
				name     string
				negative bool
				explicit bool
				wantRule string
			}{
				{name: "negative/explicit", negative: true, explicit: true, wantRule: fd.Kind().String() + ".gte"},
				{name: "negative/omitted", negative: true, wantRule: fd.Kind().String() + ".gte"},
				{name: "positive/explicit", explicit: true, wantRule: "required"},
				{name: "positive/omitted"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					msg := dynamicpb.NewMessage(md)
					var zero float64
					if tc.negative {
						zero = math.Copysign(0, -1)
					}
					if fd.Kind() == protoreflect.FloatKind {
						msg.Set(fd, protoreflect.ValueOfFloat32(float32(zero)))
					} else {
						msg.Set(fd, protoreflect.ValueOfFloat64(zero))
					}
					require.Equal(t, tc.negative, msg.Has(fd))
					require.Equal(t, !tc.negative, isEmpty(msg, fd))

					var raw *fieldmaskpb.FieldMask
					if tc.explicit {
						raw = &fieldmaskpb.FieldMask{Paths: []string{string(name)}}
					}
					mask, err := updatevalidation.ResolveMask(spec, msg, raw)
					require.NoError(t, err)
					require.Equal(t, math.Float64bits(zero), math.Float64bits(msg.Get(fd).Float()))
					if tc.explicit || tc.negative {
						paths := mask.Paths()
						require.Len(t, paths, 1)
						require.Equal(t, string(name), paths[0].Path)
					} else {
						require.Empty(t, mask.Paths())
					}

					sel := &updatevalidation.Selection{Request: msg, Resource: msg, Spec: spec, Mask: mask, OriginalMask: raw}
					err = validateUpdate(validator, msg, nil, sel)
					if tc.wantRule == "" {
						require.NoError(t, err)
						return
					}
					var validationErr *protovalidate.ValidationError
					require.ErrorAs(t, err, &validationErr)
					require.Len(t, validationErr.Violations, 1)
					violation := validationErr.Violations[0].Proto
					require.Equal(t, tc.wantRule, violation.GetRuleId())
					require.Equal(t, string(name), protovalidate.FieldPathString(violation.GetField()))
				})
			}
		})
	}
}

func signedZeroDescriptor(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()

	double, float := new(descriptorpb.FieldOptions), new(descriptorpb.FieldOptions)
	proto.SetExtension(double, validate.E_Field, validate.FieldRules_builder{Double: validate.DoubleRules_builder{Gte: new(float64(1))}.Build()}.Build())
	proto.SetExtension(float, validate.E_Field, validate.FieldRules_builder{Float: validate.FloatRules_builder{Gte: new(float32(1))}.Build()}.Build())
	for _, opts := range []*descriptorpb.FieldOptions{double, float} {
		proto.SetExtension(opts, annotations.E_FieldBehavior, []annotations.FieldBehavior{annotations.FieldBehavior_REQUIRED})
	}
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:       new("signedzerotest/resource.proto"),
		Package:    new("signedzerotest"),
		Syntax:     new("proto3"),
		Dependency: []string{"buf/validate/validate.proto", "google/api/field_behavior.proto"},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: new("Resource"),
			Field: []*descriptorpb.FieldDescriptorProto{
				{Name: new("double_value"), Number: new(int32(1)), Type: descriptorpb.FieldDescriptorProto_TYPE_DOUBLE.Enum(), Options: double},
				{Name: new("float_value"), Number: new(int32(2)), Type: descriptorpb.FieldDescriptorProto_TYPE_FLOAT.Enum(), Options: float},
			},
		}},
	}, protoregistry.GlobalFiles)
	require.NoError(t, err)
	return file.Messages().ByName("Resource")
}
