// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"encoding/json"
	"reflect"
	"strings"

	"cel.dev/cel-go/common/types"

	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"
)

// Boundary adaptation.
//
// cel-go adapts a native value lazily, on every access: json.RawMessage is
// unmarshaled, an Any is unpacked, a dynamic well-known message is merged, and
// a fixed byte array is copied each time the value is read. Charging that work
// at every possible access path (qualifier, index, membership, fold, scan) has
// to be repeated for each syntactic form, and a repeated access multiplies the
// work. Instead, activation values of those kinds are adapted ONCE, before
// evaluation, after the preflight has proved their size is within the input
// limit; evaluation then reads ready CEL values and re-adapts nothing.
//
// Lazy func() values and custom ref.Val adapters cannot be adapted in advance;
// they keep the evaluation-time charge in chargeAdaptation.

var (
	rawMessageType = reflect.TypeFor[json.RawMessage]()
	jsonNumberType = reflect.TypeFor[json.Number]()
	anyPtrType     = reflect.TypeFor[*anypb.Any]()
	dynamicPtrType = reflect.TypeFor[*dynamicpb.Message]()
)

// anyTypeURLSuffix identifies an Any whose payload is itself an Any. The cel-go
// adapter unpacks such envelopes recursively and copies the payload per layer.
const anyTypeURLSuffix = "/google.protobuf.Any"

// expensiveToAdapt reports whether cel-go does work proportional to the value's
// size each time it adapts a value of type t.
func expensiveToAdapt(t reflect.Type) bool {
	switch t {
	case rawMessageType, jsonNumberType, anyPtrType, dynamicPtrType:
		return true
	}
	return t.Kind() == reflect.Array && t.Elem().Kind() == reflect.Uint8
}

// isSliceListType reports cel-go's generic slice-backed list (sliceList[T]) for
// any element type T, e.g. a list of *anypb.Any.
func isSliceListType(t reflect.Type) bool {
	return t.Kind() == reflect.Pointer && strings.HasPrefix(t.Elem().Name(), "sliceList[")
}

// nestedAny reports an Any envelope around another Any.
func nestedAny(a *anypb.Any) bool {
	return a != nil && strings.HasSuffix(a.GetTypeUrl(), anyTypeURLSuffix)
}

// adaptInput returns values with every expensive-to-adapt leaf replaced by its
// adapted CEL value. Containers without such a leaf are returned unchanged, so
// the size records of the preflight keep describing them. The preflight has
// already bounded the total work.
func adaptInput(adapter types.Adapter, values map[string]any) map[string]any {
	out := make(map[string]any, len(values))
	for name, value := range values {
		out[name], _ = adaptValue(adapter, value, 0)
	}
	return out
}

func adaptValue(adapter types.Adapter, v any, depth int) (any, bool) {
	if v == nil || depth > maxValueDepth {
		return v, false
	}
	rv := reflect.ValueOf(v)
	t := rv.Type()
	if expensiveToAdapt(t) {
		if rv.Kind() == reflect.Pointer && rv.IsNil() {
			return v, false
		}
		return adapter.NativeToValue(v), true
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		if isFixedScalarKind(t.Elem().Kind()) {
			return v, false
		}
		elems := make([]any, rv.Len())
		changed := false
		for i := range elems {
			var c bool
			elems[i], c = adaptValue(adapter, rv.Index(i).Interface(), depth+1)
			changed = changed || c
		}
		if !changed {
			return v, false
		}
		return elems, true
	case reflect.Map:
		if isFixedScalarMapType(t) {
			return v, false
		}
		type entry struct {
			key   any
			value any
		}
		entries := make([]entry, 0, rv.Len())
		changed := false
		for iter := rv.MapRange(); iter.Next(); {
			adapted, c := adaptValue(adapter, iter.Value().Interface(), depth+1)
			entries = append(entries, entry{key: iter.Key().Interface(), value: adapted})
			changed = changed || c
		}
		if !changed {
			return v, false
		}
		if t.Key().Kind() == reflect.String {
			out := make(map[string]any, len(entries))
			for _, e := range entries {
				out[reflect.ValueOf(e.key).String()] = e.value
			}
			return out, true
		}
		out := make(map[any]any, len(entries))
		for _, e := range entries {
			out[e.key] = e.value
		}
		return out, true
	default:
		return v, false
	}
}
