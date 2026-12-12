// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package bufhelpers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"buf.build/go/protovalidate"

	"github.com/altessa-s/proto-gen-go/io/altessa/badrequest/v1"

	"github.com/altessa-s/go-atlas-core/types/ptr"
	"github.com/altessa-s/go-atlas/internal/transport/updatevalidation"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// newValidator lazily constructs the process-wide protovalidate.Validator on
// first use and memoizes both the validator and any construction error, so the
// (expensive) CEL compilation happens once. Caching the error together with the
// validator means a failed construction is reported consistently on every call
// instead of leaving a nil validator behind a dropped error.
var newValidator = sync.OnceValues(func() (protovalidate.Validator, error) {
	return protovalidate.New()
})

// BuildValidationError converts a ValidationError to a human-readable error message
// combining all violations into a single formatted message.
func BuildValidationError(ve *protovalidate.ValidationError) error {
	bldr := &strings.Builder{}
	bldr.WriteString("validation failed: ")
	for i, violation := range ve.Violations {
		if i > 0 {
			bldr.WriteString("; ")
		}

		if fieldPath := protovalidate.FieldPathString(violation.Proto.GetField()); fieldPath != "" {
			bldr.WriteString(fieldPath)
			bldr.WriteString(": ")
		}

		_, _ = fmt.Fprintf(bldr, "%s [%s]", violation.Proto.GetMessage(), violation.Proto.GetRuleId())
	}
	return errors.New(bldr.String())
}

// ReasonCoder maps a protovalidate rule ID and the violated field name to a
// service-defined, client-facing reason code. The field name is the last segment
// of the violated field path, provided because a "required" violation typically
// derives its code from it. An empty result means "no code": the resulting
// [badrequestv1.FieldViolation.Code] is left unset and downstream consumers fall
// back to the generic gRPC-status reason.
//
// go-atlas ships no built-in mapping — the set of reason codes is part of a
// service's public error contract, so the service supplies its own ReasonCoder
// (see [WithReasonCode]).
type ReasonCoder func(ruleID, fieldName string) string

// fieldMaskRulePrefix starts the ids of the standard rules of a
// google.protobuf.FieldMask field.
const fieldMaskRulePrefix = "field_mask."

// invalidFieldMaskReason is the reason of a violated field mask rule.
const invalidFieldMaskReason = "INVALID_FIELD_MASK"

// RuleReason is a [ReasonCoder] that names a violation by its rule id in
// UPPER_SNAKE_CASE. A custom rule id written that way, such as PHONE_FORMAT,
// stays as written. A standard rule id is upper-cased with dots turned into
// underscores (string.uuid becomes STRING_UUID), and a standard rule of a
// google.protobuf.FieldMask field (field_mask.in, field_mask.const) reads
// INVALID_FIELD_MASK.
func RuleReason(ruleID, _ string) string {
	if strings.HasPrefix(ruleID, fieldMaskRulePrefix) {
		return invalidFieldMaskReason
	}
	return strings.ToUpper(strings.ReplaceAll(ruleID, ".", "_"))
}

// validatorConfig holds options for [BuildValidator].
type validatorConfig struct {
	reasonCode      ReasonCoder
	statusReasons   []string
	statusReasonSet bool
}

// WithStatusReasons sets the google.rpc.ErrorInfo reason of a failed
// validation: the first of reasons, in the given order, that a violation
// carries, for example INVALID_ETAG, and INVALID_ARGUMENT when none does. A
// caller then branches on ErrorInfo alone, and the field reasons stay on the
// field violations instead of reaching the status. The domain is left empty
// for the errstatus finalizer to fill. It needs a [ReasonCoder].
func WithStatusReasons(reasons ...string) Option {
	return func(c *validatorConfig) {
		c.statusReasons = append(c.statusReasons, reasons...)
		c.statusReasonSet = true
	}
}

// invalidArgumentReason is the status reason of a failed validation whose
// violations carry none of the status reasons.
const invalidArgumentReason = "INVALID_ARGUMENT"

// Option configures [BuildValidator].
type Option func(*validatorConfig)

// WithReasonCode sets the [ReasonCoder] used to derive each field violation's
// canonical reason code. When unset, no code is emitted. A nil coder is ignored.
func WithReasonCode(fn ReasonCoder) Option {
	return func(c *validatorConfig) {
		if fn != nil {
			c.reasonCode = fn
		}
	}
}

// ReasonCodeResolver is the interface form of [ReasonCoder]: any type whose
// Resolve method matches the [ReasonCoder] signature can drive reason-code
// derivation. Prefer it (via [WithResolver]) when the mapping is stateful — e.g.
// a service catalog — and a named type reads better than a bare function; the
// two are interchangeable.
type ReasonCodeResolver interface {
	Resolve(ruleID, fieldName string) string
}

// WithResolver is the interface-based counterpart of [WithReasonCode]: it adapts
// a [ReasonCodeResolver] to the [ReasonCoder] the validator uses internally. A
// nil resolver is ignored.
func WithResolver(r ReasonCodeResolver) Option {
	return func(c *validatorConfig) {
		if r != nil {
			c.reasonCode = r.Resolve
		}
	}
}

// leafFieldName returns the last segment of a violated field path, or "" when the
// path is empty.
func leafFieldName(fp *validate.FieldPath) string {
	elements := fp.GetElements()
	if len(elements) == 0 {
		return ""
	}
	return elements[len(elements)-1].GetFieldName()
}

// BuildValidationFilter creates a filter function that determines which messages
// should be validated. Currently, allows all messages.
func BuildValidationFilter() protovalidate.FilterFunc {
	return func(message protoreflect.Message, descriptor protoreflect.Descriptor) bool {
		return true
	}
}

// BuildValidator creates a protocol buffer message validator function.
// It validates messages using protovalidate and converts errors to gRPC status codes.
func BuildValidator(filter protovalidate.Filter, opts ...Option) func(_ context.Context, msg proto.Message) error {
	var cfg validatorConfig
	for _, opt := range opts {
		opt(&cfg)
	}

	return func(ctx context.Context, msg proto.Message) error {
		validator, err := newValidator()
		if err != nil {
			return err
		}

		if selection := updatevalidation.FromContext(ctx, msg); selection != nil {
			err = validateUpdate(validator, msg, filter, selection)
		} else {
			err = validator.Validate(msg, protovalidate.WithFilter(filter))
		}
		if err == nil {
			return nil
		}

		ve, ok := errors.AsType[*protovalidate.ValidationError](err)
		if !ok {
			return err
		}
		return validationStatus(ve, cfg.reasonCode, cfg.statusReasons, cfg.statusReasonSet)
	}
}

func validationStatus(ve *protovalidate.ValidationError, reasonCode ReasonCoder, statusReasons []string, withStatusReason bool) error {
	fields := make([]*badrequestv1.FieldViolation, 0, len(ve.Violations))
	statusReason := len(statusReasons)
	for _, violation := range ve.Violations {
		field := &badrequestv1.FieldViolation{
			Message:   violation.Proto.Message,
			FieldPath: ptr.WrapNonZero(protovalidate.FieldPathString(violation.Proto.GetField())),
		}

		if reasonCode != nil {
			name := leafFieldName(violation.Proto.GetField())
			if violation.Proto.GetRuleId() == requiredRuleID && violation.RuleDescriptor == nil && violation.FieldDescriptor != nil {
				name = string(violation.FieldDescriptor.Name())
			}
			if code := reasonCode(violation.Proto.GetRuleId(), name); code != "" {
				field.Code = new(code)
				if i := slices.Index(statusReasons, code); i >= 0 && i < statusReason {
					statusReason = i
				}
			}
		}

		if field.FieldPath != nil {
			field.FieldPathComponents = make([]*badrequestv1.FieldPathComponent, 0, len(violation.Proto.GetField().GetElements()))
			for _, element := range violation.Proto.GetField().GetElements() {
				field.FieldPathComponents = append(field.FieldPathComponents, buildFieldPathComponent(element))
			}
		}

		fields = append(fields, field)
	}

	st := status.New(codes.InvalidArgument, "Validation Failed")
	st, _ = st.WithDetails(&badrequestv1.BadRequest{ //nolint:errcheck
		FieldViolations: fields,
	})
	if withStatusReason {
		reason := invalidArgumentReason
		if statusReason < len(statusReasons) {
			reason = statusReasons[statusReason]
		}
		st, _ = st.WithDetails(&errdetails.ErrorInfo{Reason: reason}) //nolint:errcheck
	}

	return interceptors.NewError(st, BuildValidationError(ve))
}

// convertFieldType maps protovalidate's *descriptorpb.FieldDescriptorProto_Type
// to *badrequestv1.FieldType. Both enums use identical numeric values
// (1..18 for the concrete proto types), so the conversion is a numeric cast.
func convertFieldType(t *descriptorpb.FieldDescriptorProto_Type) *badrequestv1.FieldType {
	if t == nil {
		return nil
	}
	v := badrequestv1.FieldType(*t)
	return &v
}

// buildFieldPathComponent converts a protovalidate FieldPathElement to a common FieldPathComponent.
func buildFieldPathComponent(element *validate.FieldPathElement) *badrequestv1.FieldPathComponent {
	fieldElement := &badrequestv1.FieldPathComponent{
		Number:       element.FieldNumber,
		Name:         element.FieldName,
		Type:         convertFieldType(element.FieldType),
		MapKeyType:   convertFieldType(element.KeyType),
		MapValueType: convertFieldType(element.ValueType),
	}

	switch s := element.Subscript.(type) {
	case *validate.FieldPathElement_Index:
		fieldElement.RepeatedField = new(true)
		fieldElement.RepeatedIndex = new(s.Index)
	case *validate.FieldPathElement_BoolKey:
		fieldElement.MapKey = &badrequestv1.FieldPathComponent_BoolKey{BoolKey: s.BoolKey}
	case *validate.FieldPathElement_IntKey:
		fieldElement.MapKey = &badrequestv1.FieldPathComponent_IntKey{IntKey: s.IntKey}
	case *validate.FieldPathElement_UintKey:
		fieldElement.MapKey = &badrequestv1.FieldPathComponent_UintKey{UintKey: s.UintKey}
	case *validate.FieldPathElement_StringKey:
		fieldElement.MapKey = &badrequestv1.FieldPathComponent_StringKey{StringKey: s.StringKey}
	}

	return fieldElement
}
