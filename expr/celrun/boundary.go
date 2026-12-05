// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"

	"cel.dev/cel-go/common/types"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"
)

// Boundary adaptation.
//
// cel-go adapts a native value lazily, on every access: json.RawMessage is
// unmarshaled, an Any is unpacked, a dynamic well-known message is merged, and a
// large byte array is copied each time the value is read. Charging that work at
// every possible access path (qualifier, index, membership, fold, scan) has to be
// repeated for each syntactic form, and a repeated access multiplies the work.
//
// The rule instead is about WHERE such a value may appear:
//
//   - As the value of a top-level variable it is adapted ONCE, before evaluation,
//     after the preflight has proved its size is within the input limit
//     (adaptTopLevel). Evaluation then reads a ready CEL value.
//   - Inside any container (slice, array, map, struct field) it is rejected by
//     the preflight with ErrBudgetExceeded, because the container would adapt it
//     again on every access. Decode such data to plain Go values or to a CEL
//     value before binding it.
//   - A lazy func() variable is checked by the same rule once, when it is first
//     resolved; a top-level expensive lazy value keeps the evaluation-time charge
//     of chargeAdaptation.

const (
	// topLevelDepth is the preflight depth of a value bound directly to a
	// top-level variable: the activation map (0), its entry (1), the concrete
	// value behind the interface (2).
	topLevelDepth = 2
	// maxCheapByteArray is the largest fixed byte array that is not treated as
	// expensive to adapt; copying it per access is negligible.
	maxCheapByteArray = 256
	anyFullName       = "google.protobuf.Any"
)

var (
	rawMessageType = reflect.TypeFor[json.RawMessage]()
	jsonNumberType = reflect.TypeFor[json.Number]()
	anyPtrType     = reflect.TypeFor[*anypb.Any]()
	dynamicPtrType = reflect.TypeFor[*dynamicpb.Message]()
)

// expensiveToAdapt reports whether cel-go does work proportional to the value's
// size each time it adapts a value of type t.
func expensiveToAdapt(t reflect.Type) bool {
	switch t {
	case rawMessageType, jsonNumberType, anyPtrType, dynamicPtrType:
		return true
	}
	return t.Kind() == reflect.Array && t.Elem().Kind() == reflect.Uint8 && t.Len() > maxCheapByteArray
}

// isSliceListType reports cel-go's generic slice-backed list (sliceList[T]) for
// any element type T, e.g. a list of *anypb.Any.
func isSliceListType(t reflect.Type) bool {
	return t.Kind() == reflect.Pointer && strings.HasPrefix(t.Elem().Name(), "sliceList[")
}

// anyEnvelopesAny reports an Any message whose payload is itself an Any. The
// pinned adapter unpacks such envelopes recursively and copies the payload per
// layer. The check is on the message descriptor, so it covers generated,
// dynamic, and protoreflect forms alike, and on the last segment of type_url, so
// both "type.googleapis.com/google.protobuf.Any" and the bare resolver name match.
func anyEnvelopesAny(m protoreflect.Message) bool {
	if m == nil || !m.IsValid() || m.Descriptor().FullName() != anyFullName {
		return false
	}
	field := m.Descriptor().Fields().ByName("type_url")
	if field == nil {
		return false
	}
	url := m.Get(field).String()
	return url[strings.LastIndex(url, "/")+1:] == anyFullName
}

// adaptTopLevel returns values with every top-level expensive-to-adapt value
// replaced by its adapted CEL value. The map is copied only when something
// changes. The preflight has already bounded the total work.
func adaptTopLevel(adapter types.Adapter, values map[string]any) map[string]any {
	var out map[string]any
	for name, value := range values {
		if value == nil {
			continue
		}
		rv := reflect.ValueOf(value)
		if !expensiveToAdapt(rv.Type()) || (rv.Kind() == reflect.Pointer && rv.IsNil()) {
			continue
		}
		if out == nil {
			out = make(map[string]any, len(values))
			maps.Copy(out, values)
		}
		out[name] = adapter.NativeToValue(value)
	}
	if out == nil {
		return values
	}
	return out
}
