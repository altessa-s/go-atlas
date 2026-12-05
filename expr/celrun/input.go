// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"time"

	"cel.dev/cel-go/common/types/ref"
)

const maxValueDepth = 64

// Input admission is a closed world: only the kinds listed in checkInput are
// accepted, everything else is rejected by default. cel-go adapts a native value
// lazily and re-adapts it on every access, so a kind with work proportional to
// its size (json.RawMessage, Any, dynamic messages, large byte arrays), a kind
// whose size the preflight cannot see (struct fields, protobuf and protoreflect
// values), or a CEL value hidden inside a native container (its size would be
// cached as one) must never reach evaluation. Add a kind only together with its
// size accounting.
const (
	// topLevelDepth is the preflight depth of a value bound directly to a
	// top-level variable: the activation map (0), its entry (1), the concrete
	// value behind the interface (2).
	topLevelDepth = 2
	// maxByteArray is the largest fixed byte array that is accepted; copying it
	// per access is negligible.
	maxByteArray = 256
	// lazyWalkLimit bounds, in nodes, the one-time walk that admitLazy makes over
	// a lazily resolved value. The application's callback is trusted with the size
	// of what it returns, but the walk itself must not be unbounded work.
	lazyWalkLimit = 1 << 20
)

var (
	timeType       = reflect.TypeFor[time.Time]()
	refValType     = reflect.TypeFor[ref.Val]()
	rawMessageType = reflect.TypeFor[json.RawMessage]()
	jsonNumberType = reflect.TypeFor[json.Number]()
)

type valueBudget struct {
	ctx       context.Context
	remaining uint64
	sizes     *evalSizes
	// nodesOnly makes a string or byte leaf cost one unit instead of its length:
	// the walk of a lazily resolved value counts nodes, because reading a leaf
	// header is O(1).
	nodesOnly bool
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

// chargeBytes charges a string or byte leaf by its length (by one unit when only
// nodes are counted).
func (b *valueBudget) chargeBytes(n int) error {
	if b.nodesOnly {
		return b.charge(1)
	}
	return b.charge(n)
}

func unsupported(t reflect.Type) error {
	return fmt.Errorf("%w: %s", ErrUnsupportedInput, t)
}

// supportedType reports whether values of static type t can be accepted. It is
// decided from the type alone, before any element is read, so a rejected
// container is never iterated or copied.
func supportedType(t reflect.Type, depth int) bool {
	if depth > maxValueDepth {
		return false
	}
	if t == timeType {
		return true
	}
	if t == jsonNumberType {
		return false // cel-go cannot adapt it: every use would be an error.
	}
	if t.Implements(refValType) {
		return false // A CEL value inside a native container would be sized as one.
	}
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	case reflect.Interface:
		return true // Checked per value.
	case reflect.Pointer:
		return supportedType(t.Elem(), depth+1)
	case reflect.Slice:
		return t != rawMessageType && supportedType(t.Elem(), depth+1)
	case reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return t.Len() <= maxByteArray
		}
		return supportedType(t.Elem(), depth+1)
	case reflect.Map:
		return supportedKey(t.Key()) && supportedType(t.Elem(), depth+1)
	default:
		return false
	}
}

// supportedKey reports the key kinds CEL maps accept.
func supportedKey(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	default:
		return false
	}
}

// checkInput charges the size of v to the budget and rejects every kind that is
// not accepted. Supported: nil, bool, integers, floats, strings, time.Time,
// time.Duration, byte slices and small byte arrays, slices, arrays and maps of
// supported values, and pointers and interfaces to them. At the top level only,
// a CEL value (ref.Val) and a lazy func() value are also accepted.
func (b *valueBudget) checkInput(v reflect.Value, depth int) (uint64, error) {
	if depth > maxValueDepth {
		return 0, &BudgetExceededError{}
	}
	if !v.IsValid() {
		return 1, nil
	}
	t := v.Type()
	if depth <= topLevelDepth {
		if t.Implements(refValType) {
			return 1, nil // Trusted CEL value; its size is accounted when it is scanned.
		}
		if t.Kind() == reflect.Func && isLazyFunc(t) {
			return 1, nil // Admitted when it is resolved (evalActivation.admitLazy).
		}
	}
	if !supportedType(t, depth) {
		return 0, unsupported(t)
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			return 1, nil
		}
		return b.checkInput(v.Elem(), depth+1)
	case reflect.String:
		if err := b.chargeBytes(v.Len()); err != nil {
			return 0, err
		}
		return max(1, uint64(v.Len())), nil
	case reflect.Slice, reflect.Array:
		return b.checkInputSlice(v, depth)
	case reflect.Map:
		return b.checkInputMap(v, depth)
	default:
		return 1, nil // Bool, numbers, time.Time.
	}
}

// isLazyFunc reports the two lazy variable shapes the activation resolves:
// func() any and func() ref.Val.
func isLazyFunc(t reflect.Type) bool {
	if t.NumIn() != 0 || t.NumOut() != 1 {
		return false
	}
	out := t.Out(0)
	return out.Kind() == reflect.Interface && (out.NumMethod() == 0 || out == refValType)
}

func (b *valueBudget) checkInputSlice(v reflect.Value, depth int) (uint64, error) {
	if v.Type().Elem().Kind() == reflect.Uint8 {
		if err := b.chargeBytes(v.Len()); err != nil {
			return 0, err
		}
		return max(1, uint64(v.Len())), nil // Byte slices and arrays are bounded by their byte length.
	}
	if err := b.charge(v.Len()); err != nil {
		return 0, err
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
