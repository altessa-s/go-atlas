// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"context"
	"math"
	"reflect"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const maxValueDepth = 64

type valueBudget struct {
	ctx       context.Context
	remaining uint64
	sizes     *evalSizes
	// expensive is set when checkInput met a value that cel-go adapts at a cost
	// proportional to its size on every access (see boundary.go).
	expensive bool
}

func (b *valueBudget) charge(n int) error {
	if err := b.ctx.Err(); err != nil {
		return &BudgetExceededError{cause: err}
	}
	if n < 0 || uint64(n) > b.remaining {
		return &BudgetExceededError{}
	}
	b.remaining -= uint64(n)
	return nil
}

func (b *valueBudget) checkInput(v reflect.Value, depth int) (uint64, error) {
	if depth > maxValueDepth {
		return 0, &BudgetExceededError{}
	}
	if !v.IsValid() || ((v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer) && v.IsNil()) {
		return 1, nil
	}
	if v.Kind() == reflect.Interface {
		return b.checkInput(v.Elem(), depth+1)
	}
	if expensiveToAdapt(v.Type()) {
		if depth > topLevelDepth {
			return 0, &BudgetExceededError{} // Nested: the container would re-adapt it on every access.
		}
		b.expensive = true
	}
	if sz, handled, err := b.checkInputProto(v, depth); handled {
		return sz, err
	}
	switch v.Kind() {
	case reflect.Pointer:
		return b.checkInput(v.Elem(), depth+1)
	case reflect.String:
		if err := b.charge(v.Len()); err != nil {
			return 0, err
		}
		return max(1, uint64(v.Len())), nil
	case reflect.Slice, reflect.Array:
		return b.checkInputSlice(v, depth)
	case reflect.Map:
		return b.checkInputMap(v, depth)
	default:
		// Remaining values are scalars or trusted application adapters.
		return 1, nil
	}
}

func (b *valueBudget) checkInputProto(v reflect.Value, depth int) (uint64, bool, error) {
	if !v.CanInterface() {
		return 0, false, nil
	}
	switch value := v.Interface().(type) {
	case proto.Message:
		sz, err := b.checkProto(value.ProtoReflect(), depth)
		if err == nil && b.sizes != nil && v.Kind() == reflect.Pointer {
			b.sizes.recordPtr(value, sz)
		}
		return sz, true, err
	case protoreflect.Message, protoreflect.List, protoreflect.Map:
		sz, err := b.checkProtoValue(value, depth)
		return sz, true, err
	case protoreflect.Value:
		sz, err := b.checkProtoValue(value.Interface(), depth)
		return sz, true, err
	default:
		return 0, false, nil
	}
}

func (b *valueBudget) checkInputSlice(v reflect.Value, depth int) (uint64, error) {
	if err := b.charge(v.Len()); err != nil {
		return 0, err
	}
	if v.Type().Elem().Kind() == reflect.Uint8 {
		return max(1, uint64(v.Len())), nil // Byte slices/arrays are bounded by their byte length.
	}
	if isFixedScalarKind(v.Type().Elem().Kind()) {
		return safeAddUint64(1, uint64(v.Len())), nil // Each scalar is covered by the collection charge.
	}
	total := uint64(1)
	for i := range v.Len() {
		elemSize, err := b.checkInput(v.Index(i), depth+1)
		if err != nil {
			return 0, err
		}
		total = safeAddUint64(total, elemSize)
	}
	if b.sizes != nil && v.Kind() == reflect.Slice && v.Len() > 0 {
		b.sizes.recordNativeSlice(v, total)
	}
	return total, nil
}

func (b *valueBudget) checkInputMap(v reflect.Value, depth int) (uint64, error) {
	if err := b.charge(v.Len()); err != nil {
		return 0, err
	}
	total := uint64(1)
	for iter := v.MapRange(); iter.Next(); {
		keySize, err := b.checkInput(iter.Key(), depth+1)
		if err != nil {
			return 0, err
		}
		valSize, err := b.checkInput(iter.Value(), depth+1)
		if err != nil {
			return 0, err
		}
		total = safeAddUint64(total, safeAddUint64(keySize, valSize))
	}
	if b.sizes != nil && v.Len() > 0 && !isFixedScalarMapType(v.Type()) {
		b.sizes.recordNativeMap(v, total)
	}
	return total, nil
}

func (b *valueBudget) checkProto(m protoreflect.Message, depth int) (uint64, error) {
	if depth > maxValueDepth {
		return 0, &BudgetExceededError{}
	}
	if !m.IsValid() {
		return 1, nil
	}
	if anyEnvelopesAny(m) {
		return 0, &BudgetExceededError{}
	}
	unknown := len(m.GetUnknown())
	if err := b.charge(unknown); err != nil {
		return 0, err
	}
	total := safeAddUint64(1, uint64(unknown))
	var err error
	m.Range(func(_ protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		err = b.charge(1)
		if err != nil {
			return false
		}
		var fieldSize uint64
		fieldSize, err = b.checkProtoValue(v.Interface(), depth+1)
		if err == nil {
			total = safeAddUint64(total, fieldSize)
		}
		return err == nil
	})
	if err != nil {
		return 0, err
	}
	if b.sizes != nil {
		b.sizes.recordPtr(m.Interface(), total)
	}
	return total, nil
}

func (b *valueBudget) checkProtoValue(value any, depth int) (uint64, error) {
	if depth > maxValueDepth {
		return 0, &BudgetExceededError{}
	}
	switch v := value.(type) {
	case protoreflect.Message:
		return b.checkProto(v, depth)
	case protoreflect.List:
		if err := b.charge(v.Len()); err != nil {
			return 0, err
		}
		total := uint64(1)
		for i := range v.Len() {
			elemSize, err := b.checkProtoValue(v.Get(i).Interface(), depth+1)
			if err != nil {
				return 0, err
			}
			total = safeAddUint64(total, elemSize)
		}
		if b.sizes != nil {
			b.sizes.recordPtr(v, total)
		}
		return total, nil
	case protoreflect.Map:
		if err := b.charge(v.Len()); err != nil {
			return 0, err
		}
		total := uint64(1)
		var err error
		v.Range(func(k protoreflect.MapKey, item protoreflect.Value) bool {
			var keySize, valSize uint64
			keySize, err = b.checkProtoValue(k.Interface(), depth+1)
			if err == nil {
				valSize, err = b.checkProtoValue(item.Interface(), depth+1)
			}
			if err == nil {
				total = safeAddUint64(total, safeAddUint64(keySize, valSize))
			}
			return err == nil
		})
		if err != nil {
			return 0, err
		}
		if b.sizes != nil {
			b.sizes.recordPtr(v, total)
		}
		return total, nil
	case string:
		if err := b.charge(len(v)); err != nil {
			return 0, err
		}
		return max(1, uint64(len(v))), nil
	case []byte:
		if err := b.charge(len(v)); err != nil {
			return 0, err
		}
		return max(1, uint64(len(v))), nil
	default:
		return 1, b.charge(0)
	}
}

func isFixedScalarKind(k reflect.Kind) bool {
	switch k {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}

func isFixedScalarMapType(t reflect.Type) bool {
	return isFixedScalarKind(t.Key().Kind()) && isFixedScalarKind(t.Elem().Kind())
}

func safeAddUint64(x, y uint64) uint64 {
	if y > math.MaxUint64-x {
		return math.MaxUint64
	}
	return x + y
}
