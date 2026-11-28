// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package updatevalidation

import (
	"math"

	"github.com/altessa-s/go-aip/fieldbehavior"
	"github.com/altessa-s/go-aip/fieldmask/update"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

// ResolveMask resolves a request mask using protobuf presence for signed zero.
func ResolveMask(spec *update.Spec, resource proto.Message, raw *fieldmaskpb.FieldMask) (update.ResolvedMask, error) {
	if raw == nil && resource != nil && visitNegativeZeros(resource.ProtoReflect(), fieldbehavior.DefaultMaxDepth, nil) {
		// go-aip compares implicit scalars to their default. Use a private
		// copy for path selection so validation and writes see the original values.
		resource = proto.Clone(resource)
		visitNegativeZeros(resource.ProtoReflect(), fieldbehavior.DefaultMaxDepth, func(msg protoreflect.Message, fd protoreflect.FieldDescriptor) {
			if fd.Kind() == protoreflect.FloatKind {
				msg.Set(fd, protoreflect.ValueOfFloat32(1))
			} else {
				msg.Set(fd, protoreflect.ValueOfFloat64(1))
			}
		})
	}
	return spec.ResolveMask(resource, raw)
}

// visitNegativeZeros follows the paths that mask synthesis can descend into.
// A nil visitor stops the walk at the first match.
func visitNegativeZeros(msg protoreflect.Message, depth int, visit func(protoreflect.Message, protoreflect.FieldDescriptor)) bool {
	const negativeZeroBits = 1 << 63
	if depth == 0 || !msg.IsValid() {
		return false
	}
	found := false
	msg.Range(func(fd protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case fd.IsList() || fd.IsMap():
			// The resolver selects collections by length and expands allowed map
			// entries using Has for their descendants.
		case fd.Message() != nil:
			found = visitNegativeZeros(value.Message(), depth-1, visit) || found
		case !fd.HasPresence() && (fd.Kind() == protoreflect.FloatKind || fd.Kind() == protoreflect.DoubleKind):
			if math.Float64bits(value.Float()) == negativeZeroBits {
				found = true
				if visit != nil {
					visit(msg, fd)
				}
			}
		}
		return !found || visit != nil
	})
	return found
}
