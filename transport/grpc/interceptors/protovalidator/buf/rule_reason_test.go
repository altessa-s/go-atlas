// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package bufhelpers_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"

	bufhelpers "github.com/altessa-s/go-atlas/transport/grpc/interceptors/protovalidator/buf"
	badrequestv1 "github.com/altessa-s/proto-gen-go/io/altessa/badrequest/v1"
)

func TestRuleReason(t *testing.T) {
	t.Parallel()

	for rule, want := range map[string]string{
		"PHONE_FORMAT":     "PHONE_FORMAT",
		"INVALID_ETAG":     "INVALID_ETAG",
		"string.uuid":      "STRING_UUID",
		"string.min_len":   "STRING_MIN_LEN",
		"required":         "REQUIRED",
		"field_mask.in":    "INVALID_FIELD_MASK",
		"field_mask.const": "INVALID_FIELD_MASK",
	} {
		require.Equal(t, want, bufhelpers.RuleReason(rule, "field"), rule)
	}
}

func TestBuildValidator_StatusReasons(t *testing.T) {
	t.Parallel()

	msg := newReq(t)
	msg.Set(msg.Descriptor().Fields().ByName("name"), protoreflect.ValueOfString("a"))

	reasons := func(opts ...bufhelpers.Option) (field, info string) {
		st, ok := status.FromError(bufhelpers.BuildValidator(bufhelpers.BuildValidationFilter(), opts...)(t.Context(), msg))
		require.True(t, ok)
		for _, d := range st.Details() {
			switch d := d.(type) {
			case *badrequestv1.BadRequest:
				field = d.GetFieldViolations()[0].GetCode()
			case *errdetails.ErrorInfo:
				info = d.GetReason()
			}
		}
		return field, info
	}

	field, info := reasons(bufhelpers.WithReasonCode(bufhelpers.RuleReason))
	require.Equal(t, "STRING_MIN_LEN", field)
	require.Empty(t, info, "no status reason without WithStatusReasons")

	field, info = reasons(bufhelpers.WithReasonCode(bufhelpers.RuleReason), bufhelpers.WithStatusReasons("INVALID_ETAG", "STRING_MIN_LEN"))
	require.Equal(t, "STRING_MIN_LEN", field)
	require.Equal(t, "STRING_MIN_LEN", info)

	field, info = reasons(bufhelpers.WithReasonCode(bufhelpers.RuleReason), bufhelpers.WithStatusReasons("INVALID_ETAG"))
	require.Equal(t, "STRING_MIN_LEN", field)
	require.Equal(t, "INVALID_ARGUMENT", info, "a reason outside the list stays on the field")
}
