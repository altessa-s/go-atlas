// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package protovalidator

import (
	"context"
	"errors"

	"github.com/altessa-s/go-aip/fieldinfo"

	"github.com/altessa-s/go-atlas/internal/transport/updatevalidation"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	badrequestv1 "github.com/altessa-s/proto-gen-go/io/altessa/badrequest/v1"
)

func normalizeFieldFormats(ctx context.Context, req proto.Message) error {
	sel := updatevalidation.FromContext(ctx, req)
	if sel == nil {
		return fieldinfo.Normalize(req)
	}

	checker := fieldinfo.NewChecker()
	if !checker.HasFormats(req.ProtoReflect().Descriptor()) {
		return nil
	}
	body, err := sel.ProjectFormats()
	if err != nil {
		return interceptors.NewError(status.New(codes.Internal, "Internal Error"), err)
	}
	if err := checker.Normalize(body); err != nil {
		return err
	}
	copyNormalizedFormats(checker, req.ProtoReflect(), body.ProtoReflect())
	return nil
}

// copyNormalizedFormats writes the projected values back by field, list index,
// and map key, preserving the original messages and unselected entries.
func copyNormalizedFormats(checker *fieldinfo.Checker, dst, src protoreflect.Message) {
	if !src.IsValid() || !checker.HasFormats(src.Descriptor()) {
		return
	}
	src.Range(func(fd protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case checker.HasFieldFormat(fd):
			copyFormattedField(dst, fd, value)
		case fd.IsMap() && fd.MapValue().Message() != nil:
			target := dst.Mutable(fd).Map()
			value.Map().Range(func(key protoreflect.MapKey, item protoreflect.Value) bool {
				if child := item.Message(); child.IsValid() {
					copyNormalizedFormats(checker, target.Mutable(key).Message(), child)
				}
				return true
			})
		case fd.IsList() && fd.Message() != nil:
			target, items := dst.Mutable(fd).List(), value.List()
			for i := range items.Len() {
				copyNormalizedFormats(checker, target.Get(i).Message(), items.Get(i).Message())
			}
		case !fd.IsMap() && fd.Message() != nil:
			copyNormalizedFormats(checker, dst.Mutable(fd).Message(), value.Message())
		}
		return true
	})
}

func copyFormattedField(dst protoreflect.Message, fd protoreflect.FieldDescriptor, value protoreflect.Value) {
	switch {
	case fd.IsMap():
		target := dst.Mutable(fd).Map()
		value.Map().Range(func(key protoreflect.MapKey, item protoreflect.Value) bool {
			target.Set(key, item)
			return true
		})
	case fd.IsList():
		target, items := dst.Mutable(fd).List(), value.List()
		for i := range items.Len() {
			target.Set(i, items.Get(i))
		}
	default:
		dst.Set(fd, value)
	}
}

func fieldFormatStatus(err error) *status.Status {
	if st, ok := status.FromError(err); ok {
		return st
	}
	violation, ok := errors.AsType[*fieldinfo.ViolationError](err)
	if !ok || len(violation.Violations) == 0 {
		return status.New(codes.InvalidArgument, "Validation Failed")
	}

	fields := make([]*badrequestv1.FieldViolation, 0, len(violation.Violations))
	for _, v := range violation.Violations {
		fields = append(fields, &badrequestv1.FieldViolation{FieldPath: new(v.Path), Message: new(v.Reason)})
	}
	first := violation.Violations[0]
	st := status.New(codes.InvalidArgument, first.Path+": "+first.Reason)
	if detailed, err := st.WithDetails(&badrequestv1.BadRequest{FieldViolations: fields}); err == nil {
		return detailed
	}
	return st
}
