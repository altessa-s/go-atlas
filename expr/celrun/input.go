// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"time"
	"unicode/utf8"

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
	// maxArrayBytes is the largest fixed-size array (in bytes) that is accepted;
	// reflection copies an array element by value, so a large one would be copied
	// before any budget is checked, and again on every access.
	maxArrayBytes = 1024
	// lazyWalkLimit bounds, in nodes, the one-time walk that admitLazy makes over
	// a lazily resolved value. The application's callback is trusted with the size
	// of what it returns, but the walk itself must not be unbounded work.
	lazyWalkLimit = 1 << 20
)

var (
	timeType     = reflect.TypeFor[time.Time]()
	durationType = reflect.TypeFor[time.Duration]()
	refValType   = reflect.TypeFor[ref.Val]()
	byteType     = reflect.TypeFor[byte]()
)

type valueBudget struct {
	ctx       context.Context
	remaining uint64
	sizes     *evalSizes
	// types memoizes supportedType: the decision depends on the type alone, and a
	// slice or map of a million elements has one element type.
	types map[reflect.Type]bool
	// nodesOnly makes a string or byte leaf cost nothing beyond the slot its container
	// already paid for: the walk of a lazily resolved value counts nodes, because
	// reading a leaf header is O(1).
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

// chargeBytes charges a string or byte leaf by its length. In a nodes-only walk a
// leaf costs nothing extra: its slot is already paid by the container that holds
// it (or it is a single top-level value).
func (b *valueBudget) chargeBytes(n int) error {
	if b.nodesOnly {
		return b.charge(0)
	}
	return b.charge(n)
}

// maxTypeNameInError bounds the type name placed in an error: the type of an adversarial
// binding can be nested to any depth and its full name would be formatted into the message.
const maxTypeNameInError = 120

func (b *valueBudget) supported(t reflect.Type) bool {
	if ok, seen := b.types[t]; seen {
		return ok
	}
	if b.types == nil {
		b.types = make(map[reflect.Type]bool)
	}
	ok := supportedType(t)
	b.types[t] = ok
	return ok
}

func unsupported(t reflect.Type) error {
	name := t.String()
	if len(name) > maxTypeNameInError {
		cut := maxTypeNameInError - len("...") // The ellipsis stays inside the limit.
		for cut > 0 && !utf8.RuneStart(name[cut]) {
			cut-- // Never split a multi-byte rune.
		}
		name = name[:cut] + "..."
	}
	return fmt.Errorf("%w: %s", ErrUnsupportedInput, name)
}

// supportedType reports whether values of static type t can be accepted. It is
// decided from the type alone, before any element is read, so a rejected
// container is never iterated or copied. A recursive type (type Tree []Tree) is
// accepted while it is being examined; the walk over a value bounds its depth.
func supportedType(t reflect.Type) bool {
	return supportedTypeSeen(t, map[reflect.Type]bool{}, 0)
}

// supportedTypeSeen bounds the nesting of the type by maxValueDepth too: an empty
// slice has no value to walk, but its element type is still inspected here.
func supportedTypeSeen(t reflect.Type, seen map[reflect.Type]bool, depth int) bool {
	if depth > maxValueDepth {
		return false
	}
	if t == timeType || t == durationType {
		return true
	}
	if seen[t] {
		return true
	}
	seen[t] = true
	if !plainNamedType(t) {
		return false
	}
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	case reflect.Interface:
		return t.NumMethod() == 0 // any: every value is checked on its own.
	case reflect.Slice:
		return supportedTypeSeen(t.Elem(), seen, depth+1)
	case reflect.Array:
		return t.Size() <= maxArrayBytes && supportedTypeSeen(t.Elem(), seen, depth+1)
	case reflect.Map:
		return supportedKey(t.Key()) && supportedTypeSeen(t.Elem(), seen, depth+1)
	default:
		return false // Pointers, structs, functions, channels, complex numbers.
	}
}

// plainNamedType reports a predeclared, unnamed, or defined type without exported methods. A
// defined type with exported methods may implement an interface cel-go's adapter treats
// specially (ref.Val, proto.Message, protoreflect values, json.Number, ...), so it
// is not accepted: that decision is by capability, not by Kind.
func plainNamedType(t reflect.Type) bool {
	if t.Name() == "" || t.PkgPath() == "" {
		return true // Unnamed composite or predeclared type.
	}
	return t.NumMethod() == 0 && reflect.PointerTo(t).NumMethod() == 0
}

// supportedKey reports the key types CEL maps accept.
func supportedKey(t reflect.Type) bool {
	if !plainNamedType(t) {
		return false
	}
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
// time.Duration, []byte, and slices, small arrays and maps of supported values
// (plain named types without exported methods only). Pointers are not accepted. At the top
// level only, a CEL value (ref.Val) and a lazy func() value are also accepted; a
// ref.Val is TRUSTED: the application that builds it owns the adaptation work of
// whatever it wraps (a CEL list over raw JSON, for example).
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
			if v.IsNil() {
				return 0, unsupported(t) // The resolver would call a nil function.
			}
			return 1, nil // Admitted when it is resolved (evalActivation.admitLazy).
		}
	}
	if !b.supported(t) {
		return 0, unsupported(t)
	}
	switch v.Kind() {
	case reflect.Interface:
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
		return 1, nil // Bool, numbers, time.Time, time.Duration.
	}
}

var (
	lazyAnyType    = reflect.TypeFor[func() any]()
	lazyRefValType = reflect.TypeFor[func() ref.Val]()
)

// isLazyFunc reports the two lazy variable shapes the activation resolves, by exact
// type: the resolver switches on func() any and func() ref.Val, so a defined function
// type with the same signature would be admitted here and never resolved.
func isLazyFunc(t reflect.Type) bool { return t == lazyAnyType || t == lazyRefValType }

func (b *valueBudget) checkInputSlice(v reflect.Value, depth int) (uint64, error) {
	if v.Type().Elem() == byteType {
		if err := b.chargeBytes(v.Len()); err != nil {
			return 0, err
		}
		return max(1, uint64(v.Len())), nil // A slice or array of byte is one CEL bytes value bounded by its length.
	}
	if isFixedScalarKind(v.Type().Elem().Kind()) {
		if v.Len() > 0 && depth+1 > maxValueDepth {
			return 0, &BudgetExceededError{}
		}
		n := v.Len()
		if b.nodesOnly {
			n = 0 // Reading a scalar slice is O(1): nothing is walked, and its slot is paid by its container.
		}
		if err := b.charge(n); err != nil {
			return 0, err
		}
		return safeAddUint64(1, uint64(v.Len())), nil // Each scalar is covered by the collection charge.
	}
	if err := b.charge(v.Len()); err != nil {
		return 0, err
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
	n := v.Len()
	if b.nodesOnly {
		n *= 2 // The walk visits the key and the value of every entry.
	}
	if err := b.charge(n); err != nil {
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
