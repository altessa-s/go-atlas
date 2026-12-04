// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"context"
	"reflect"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const maxValueDepth = 64

type valueBudget struct {
	ctx       context.Context
	remaining uint64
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

func (b *valueBudget) checkInput(v reflect.Value, depth int) error {
	if depth > maxValueDepth {
		return &BudgetExceededError{}
	}
	if v.IsValid() && v.CanInterface() {
		switch value := v.Interface().(type) {
		case proto.Message:
			return b.checkProto(value.ProtoReflect(), depth)
		case protoreflect.Message, protoreflect.List, protoreflect.Map:
			return b.checkProtoValue(value, depth)
		case protoreflect.Value:
			return b.checkProtoValue(value.Interface(), depth)
		}
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		return b.checkInput(v.Elem(), depth+1)
	case reflect.String:
		return b.charge(v.Len())
	case reflect.Slice, reflect.Array:
		if err := b.charge(v.Len()); err != nil {
			return err
		}
		switch v.Type().Elem().Kind() {
		case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
			return nil // Each scalar is covered by the collection charge.
		default:
			// These elements may contain variable-size data.
		}
		for i := range v.Len() {
			if err := b.checkInput(v.Index(i), depth+1); err != nil {
				return err
			}
		}
	case reflect.Map:
		if err := b.charge(v.Len()); err != nil {
			return err
		}
		for iter := v.MapRange(); iter.Next(); {
			if err := b.checkInput(iter.Key(), depth+1); err != nil {
				return err
			}
			if err := b.checkInput(iter.Value(), depth+1); err != nil {
				return err
			}
		}
	default:
		// Remaining values are scalars or trusted application adapters.
	}
	return nil
}

func (b *valueBudget) checkProto(m protoreflect.Message, depth int) error {
	if depth > maxValueDepth {
		return &BudgetExceededError{}
	}
	if err := b.charge(len(m.GetUnknown())); err != nil {
		return err
	}
	var err error
	m.Range(func(_ protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		err = b.charge(1)
		if err == nil {
			err = b.checkProtoValue(v.Interface(), depth+1)
		}
		return err == nil
	})
	return err
}

func (b *valueBudget) checkProtoValue(value any, depth int) error {
	if depth > maxValueDepth {
		return &BudgetExceededError{}
	}
	switch v := value.(type) {
	case protoreflect.Message:
		return b.checkProto(v, depth)
	case protoreflect.List:
		if err := b.charge(v.Len()); err != nil {
			return err
		}
		for i := range v.Len() {
			if err := b.checkProtoValue(v.Get(i).Interface(), depth+1); err != nil {
				return err
			}
		}
	case protoreflect.Map:
		if err := b.charge(v.Len()); err != nil {
			return err
		}
		var err error
		v.Range(func(k protoreflect.MapKey, item protoreflect.Value) bool {
			err = b.checkProtoValue(k.Interface(), depth+1)
			if err == nil {
				err = b.checkProtoValue(item.Interface(), depth+1)
			}
			return err == nil
		})
		return err
	case string:
		return b.charge(len(v))
	case []byte:
		return b.charge(len(v))
	}
	return b.charge(0)
}
