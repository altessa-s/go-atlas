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
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/cost"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/overloads"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/interpreter"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"
)

// Unified size and cost accounting model:
//
//  1. Size unit S(v) >= 1: every value occupies at least one unit so empty leaves
//     ("", b"", [], {}) cannot be stacked in a DAG at zero cost.
//       - Scalars (bool, int, uint, double, duration, timestamp, null, type): 1
//       - Strings and bytes: max(1, len(v)) bytes
//       - Optionals: 1 when empty; 1 + S(inner) when present
//       - Lists: 1 + sum(S(elem))
//       - Maps: 1 + sum(S(key) + S(val))
//       - Protobuf messages: 1 + len(unknown) + sum(S(field))
//
//  2. O(1) size availability without scanning operands:
//       - Preflight input checking records S(v) in per-evaluation evalSizes for
//         variable-width native slices, native maps, and protobuf messages.
//       - Fixed-width native scalar slices ([]bool, []int*, []uint*, []float*) and
//         fixed-width scalar maps compute S(v) directly from Size() in O(1).
//       - CEL list/map constructors and list concatenation (including comprehension
//         mutable accumulators) compute and record S(result) at construction time
//         from O(1) child sizes.
//       - Only uncached custom adapters or lazy bindings fall back to a single
//         bounded traversal capped at the remaining evaluation budget with
//         CheckInterrupt() polling, memoizing S(v) on completion.
//
//  3. Shared per-evaluation budget deduction before execution:
//       - Operators that scan, copy, convert, or allocate (==, !=, in, <, <=, >, >=,
//         +, contains, startsWith, endsWith, matches, size, type conversions, and
//         large list/map constructors) deduct their charge from the shared
//         cost.Tracker via budgetEstimator BEFORE executing the underlying operation.
//       - Overruns immediately trigger CostLimitExceeded (ErrBudgetExceeded) so
//         neither repeated comprehension iterations nor || / && error absorption can
//         bypass the limit.
//       - Map `in` performs an O(1) hash lookup and charges only S(needle), never
//         scanning the map.

const (
	binaryArity              = 2
	mapPairArity             = 2
	containsDivisor          = 100
	containsRoundBias        = containsDivisor - 1
	lazyVarsInitCap          = 4
	timezoneLoadCost         = 500
	maxTimezoneOffsetHours   = 23
	maxTimezoneOffsetMinutes = 59
	minutesPerHour           = 60
	secondsPerMinute         = 60
	nanosPerMillisecond      = 1_000_000
	maxBoolStringLen         = 5
	celrunChargeFn           = "\x00celrun.charge"
)

var (
	byteType         = reflect.TypeFor[byte]()
	anySliceListType = reflect.TypeOf(types.NewList(types.DefaultTypeAdapter, []any(nil)))
	dynamicListType  = reflect.TypeOf(types.NewDynamicList(types.DefaultTypeAdapter, [1]string{}))
)

type chargeCall struct{}

func (chargeCall) Function() string   { return celrunChargeFn }
func (chargeCall) OverloadID() string { return celrunChargeFn }

var singletonChargeCall cost.Call = chargeCall{}

type budgetEstimator struct{}

func (budgetEstimator) CallCost(function, _ string, args []ref.Val, _ ref.Val) *uint64 {
	if function == celrunChargeFn && len(args) == 1 {
		if amount, ok := args[0].(types.Uint); ok {
			v := uint64(amount)
			return &v
		}
	}
	return nil
}

type sliceSizeKey struct {
	elem   any
	length int
}

type mapSizeKey struct {
	ptr uintptr
	typ reflect.Type
}

// evalSizes stores per-evaluation deep sizes S(v) for variable-width native
// inputs and dynamically constructed CEL collections.
type evalSizes struct {
	ptrSizes    map[any]uint64
	sliceSizes  map[sliceSizeKey]uint64
	mapSizes    map[mapSizeKey]uint64
	mutableKeys map[any]sliceSizeKey
}

func (s *evalSizes) recordPtr(ptr any, size uint64) {
	if s == nil || ptr == nil {
		return
	}
	rv := reflect.ValueOf(ptr)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return
	}
	if s.ptrSizes == nil {
		s.ptrSizes = make(map[any]uint64)
	}
	s.ptrSizes[ptr] = size
}

func (s *evalSizes) lookupPtr(ptr any) (uint64, bool) {
	if s == nil || s.ptrSizes == nil || ptr == nil {
		return 0, false
	}
	rv := reflect.ValueOf(ptr)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return 0, false
	}
	sz, ok := s.ptrSizes[ptr]
	return sz, ok
}

func (s *evalSizes) recordNativeSlice(v reflect.Value, size uint64) {
	if s == nil || v.Kind() != reflect.Slice || v.Len() == 0 {
		return
	}
	if s.sliceSizes == nil {
		s.sliceSizes = make(map[sliceSizeKey]uint64)
	}
	s.sliceSizes[sliceSizeKey{elem: v.Index(0).Addr().Interface(), length: v.Len()}] = size
}

func (s *evalSizes) recordNativeMap(v reflect.Value, size uint64) {
	if s == nil || v.Kind() != reflect.Map || v.Len() == 0 {
		return
	}
	if s.mapSizes == nil {
		s.mapSizes = make(map[mapSizeKey]uint64)
	}
	s.mapSizes[mapSizeKey{ptr: v.Pointer(), typ: v.Type()}] = size
}

func (s *evalSizes) invalidateMutableList(mut traits.MutableLister) {
	if s == nil || mut == nil {
		return
	}
	if s.ptrSizes != nil {
		delete(s.ptrSizes, mut)
	}
	if s.mutableKeys != nil {
		if prev, exists := s.mutableKeys[mut]; exists {
			delete(s.sliceSizes, prev)
			delete(s.mutableKeys, mut)
		}
	}
}

func (s *evalSizes) recordDeepSize(val ref.Val, size uint64) {
	if s == nil || val == nil {
		return
	}
	if mut, isMutable := val.(traits.MutableLister); isMutable {
		s.recordMutableList(mut, size)
		return
	}
	s.recordPtr(val, size)
	// Never call Value() on a lazy concatList, which would materialize all elements.
	if reflect.TypeOf(val) == concatListType {
		return
	}
	raw := val.Value()
	if raw == nil {
		return
	}
	rv := reflect.ValueOf(raw)
	switch rv.Kind() {
	case reflect.Slice:
		if rv.Len() > 0 && !isFixedScalarKind(rv.Type().Elem().Kind()) {
			s.recordNativeSlice(rv, size)
		}
	case reflect.Map:
		if rv.Len() > 0 && !isFixedScalarMapType(rv.Type()) {
			s.recordNativeMap(rv, size)
		}
	case reflect.Pointer:
		s.recordPtr(raw, size)
	default:
	}
}

func (s *evalSizes) recordMutableList(mut traits.MutableLister, size uint64) {
	if s == nil || mut == nil {
		return
	}
	s.recordPtr(mut, size)
	elems, ok := mut.Value().([]ref.Val)
	if !ok || len(elems) == 0 {
		return
	}
	if s.mutableKeys == nil {
		s.mutableKeys = make(map[any]sliceSizeKey)
	}
	if prev, exists := s.mutableKeys[mut]; exists {
		delete(s.sliceSizes, prev)
	}
	if s.sliceSizes == nil {
		s.sliceSizes = make(map[sliceSizeKey]uint64)
	}
	key := sliceSizeKey{elem: &elems[0], length: len(elems)}
	s.mutableKeys[mut] = key
	s.sliceSizes[key] = size
}

// evalActivation wraps the caller's activation map with per-evaluation deep
// size metadata, isolated lazy variable caching, and the active ExecutionFrame.
type evalActivation struct {
	vars       map[string]any
	lazy       map[string]any
	sizes      evalSizes
	frame      *interpreter.ExecutionFrame
	ctx        context.Context
	inputLimit uint64
}

func (a *evalActivation) ResolveName(name string) (any, bool) {
	if a.vars == nil {
		return nil, false
	}
	v, found := a.vars[name]
	if !found {
		return nil, false
	}
	if a.lazy != nil {
		if resolved, ok := a.lazy[name]; ok {
			return resolved, true
		}
	}
	var resolved any
	switch fn := v.(type) {
	case func() ref.Val:
		resolved = fn()
	case func() any:
		resolved = fn()
	default:
		return v, true
	}
	resolved = a.admitLazy(resolved)
	if a.lazy == nil {
		a.lazy = make(map[string]any, lazyVarsInitCap)
	}
	a.lazy[name] = resolved
	return resolved, true
}

// lazyWalkLimit bounds the one-time walk that admitLazy makes over a lazily
// resolved value. The application's callback is trusted with the size of what it
// returns (it is not part of the input limit), but the walk itself must not be
// unbounded work.
const lazyWalkLimit = 1 << 20

// admitLazy applies the input rules of boundary.go to a lazily resolved value,
// once, when it is first read: an expensive-to-adapt value nested inside a
// container, an Any around an Any, or a value too large to walk makes the
// variable a budget error. A top-level expensive value keeps the evaluation-time
// charge of chargeAdaptation.
func (a *evalActivation) admitLazy(resolved any) any {
	if resolved == nil {
		return resolved
	}
	if _, isVal := resolved.(ref.Val); isVal {
		return resolved
	}
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	budget := valueBudget{ctx: ctx, remaining: lazyWalkLimit}
	if _, err := budget.checkInput(reflect.ValueOf(resolved), topLevelDepth); err != nil {
		return types.WrapErr(err)
	}
	return resolved
}

func (*evalActivation) Parent() interpreter.Activation { return nil }

func evalActivationFromFrame(frame *interpreter.ExecutionFrame) *evalActivation {
	if frame == nil {
		return nil
	}
	var cur interpreter.Activation = frame
	for cur != nil {
		if act, ok := cur.(*evalActivation); ok {
			return act
		}
		if scoped, ok := cur.(interface{ Scope() interpreter.Activation }); ok {
			if act, ok := scoped.Scope().(*evalActivation); ok {
				return act
			}
		}
		cur = cur.Parent()
	}
	return nil
}

func evalSizesFromFrame(frame *interpreter.ExecutionFrame) *evalSizes {
	if act := evalActivationFromFrame(frame); act != nil {
		return &act.sizes
	}
	return nil
}

func resolveExecutionFrame(vars interpreter.Activation) (*interpreter.ExecutionFrame, bool) {
	if frame, ok := vars.(*interpreter.ExecutionFrame); ok {
		return frame, false
	}
	if act, ok := vars.(*evalActivation); ok && act.frame != nil {
		return act.frame, true
	}
	return nil, false
}

func remainingBudget(frame *interpreter.ExecutionFrame, limit uint64) uint64 {
	if frame == nil {
		return limit
	}
	costs := frame.CostTracker()
	if costs == nil {
		return limit
	}
	used := costs.ActualCost()
	if used >= limit {
		return 0
	}
	return limit - used
}

func deductCost(frame *interpreter.ExecutionFrame, id int64, amount uint64) {
	if frame == nil {
		return
	}
	if costs := frame.CostTracker(); costs != nil {
		costs.EvalUnary(frame, id, singletonChargeCall, types.Uint(amount), nil)
	}
}

func exceedBudget(frame *interpreter.ExecutionFrame, id int64, limit uint64) ref.Val {
	deductCost(frame, id, safeAddUint64(limit, 1))
	return types.WrapErr(&BudgetExceededError{})
}

type binaryOp func(frame *interpreter.ExecutionFrame, id int64, lhs, rhs ref.Val) ref.Val
type unaryOp func(frame *interpreter.ExecutionFrame, id int64, arg ref.Val) ref.Val

type boundedBinary struct {
	call interpreter.InterpretableCall
	lhs  interpreter.InterpretableV2
	rhs  interpreter.InterpretableV2
	op   binaryOp
}

func (b *boundedBinary) ID() int64                           { return b.call.ID() }
func (b *boundedBinary) Function() string                    { return b.call.Function() }
func (b *boundedBinary) OverloadID() string                  { return b.call.OverloadID() }
func (b *boundedBinary) Args() []interpreter.InterpretableV2 { return b.call.Args() }
func (b *boundedBinary) Eval(ctx interpreter.Activation) ref.Val {
	return interpreter.EvalActivation(ctx, b.Exec)
}

func (b *boundedBinary) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	lVal := b.lhs.Exec(frame)
	if types.IsError(lVal) {
		return lVal
	}
	if types.IsUnknown(lVal) {
		rVal := b.rhs.Exec(frame)
		if rUnk, ok := rVal.(*types.Unknown); ok {
			if lUnk, ok := lVal.(*types.Unknown); ok {
				return types.MergeUnknowns(lUnk, rUnk)
			}
		}
		return lVal
	}
	rVal := b.rhs.Exec(frame)
	if types.IsError(rVal) || types.IsUnknown(rVal) {
		return rVal
	}
	res := b.op(frame, b.call.ID(), lVal, rVal)
	return labelErr(b.call.ID(), res)
}

type boundedUnary struct {
	call interpreter.InterpretableCall
	arg  interpreter.InterpretableV2
	op   unaryOp
}

func (u *boundedUnary) ID() int64                           { return u.call.ID() }
func (u *boundedUnary) Function() string                    { return u.call.Function() }
func (u *boundedUnary) OverloadID() string                  { return u.call.OverloadID() }
func (u *boundedUnary) Args() []interpreter.InterpretableV2 { return u.call.Args() }
func (u *boundedUnary) Eval(ctx interpreter.Activation) ref.Val {
	return interpreter.EvalActivation(ctx, u.Exec)
}

func (u *boundedUnary) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	argVal := u.arg.Exec(frame)
	if types.IsError(argVal) || types.IsUnknown(argVal) {
		return argVal
	}
	res := u.op(frame, u.call.ID(), argVal)
	return labelErr(u.call.ID(), res)
}

type boundedList struct {
	interpreter.InterpretableConstructor
	elems   []interpreter.InterpretableV2
	adapter types.Adapter
	limit   uint64
}

func (b *boundedList) Eval(ctx interpreter.Activation) ref.Val {
	return interpreter.EvalActivation(ctx, b.Exec)
}

func (b *boundedList) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	deductCost(frame, b.ID(), max(cost.ListCreateBaseCost, uint64(len(b.elems))))
	elemVals := make([]ref.Val, len(b.elems))
	var unk *types.Unknown
	sizes := evalSizesFromFrame(frame)
	total := uint64(1)
	allKnown := sizes != nil
	for i, elem := range b.elems {
		elemVal := elem.Exec(frame)
		switch v := elemVal.(type) {
		case *types.Err:
			return v
		case *types.Unknown:
			if unk == nil {
				unk = v
			} else {
				unk = types.MergeUnknowns(unk, v)
			}
		default:
			if allKnown {
				if elemSize, ok := sizes.peekDeepSize(elemVal, 0); ok {
					total = safeAddUint64(total, elemSize)
				} else {
					allKnown = false
				}
			}
		}
		elemVals[i] = elemVal
	}
	if unk != nil {
		return unk
	}
	res := types.NewRefValList(b.adapter, elemVals)
	if allKnown {
		sizes.recordPtr(res, total)
	}
	return res
}

type boundedMap struct {
	interpreter.InterpretableConstructor
	keys    []interpreter.InterpretableV2
	vals    []interpreter.InterpretableV2
	adapter types.Adapter
	limit   uint64
}

func (b *boundedMap) Eval(ctx interpreter.Activation) ref.Val {
	return interpreter.EvalActivation(ctx, b.Exec)
}

func (b *boundedMap) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	deductCost(frame, b.ID(), max(cost.MapCreateBaseCost, uint64(len(b.keys))))
	entries := make(map[ref.Val]ref.Val, len(b.keys))
	var unk *types.Unknown
	for i, key := range b.keys {
		keyVal := key.Exec(frame)
		switch v := keyVal.(type) {
		case *types.Err:
			return v
		case *types.Unknown:
			if unk == nil {
				unk = v
			} else {
				unk = types.MergeUnknowns(unk, v)
			}
		}
		valVal := b.vals[i].Exec(frame)
		switch v := valVal.(type) {
		case *types.Err:
			return v
		case *types.Unknown:
			if unk == nil {
				unk = v
			} else {
				unk = types.MergeUnknowns(unk, v)
			}
		}
		if unk != nil {
			continue
		}
		if s, ok := keyVal.(types.String); ok && len(s) > 0 {
			deductCost(frame, b.ID(), uint64(len(s)))
		}
		entries[keyVal] = valVal
	}
	if unk != nil {
		return unk
	}
	res := types.NewRefValMap(b.adapter, entries)
	if sizes := evalSizesFromFrame(frame); sizes != nil {
		total := uint64(1)
		allKnown := true
		for key, elem := range entries {
			keySize, ok := sizes.peekDeepSize(key, 0)
			if !ok {
				allKnown = false
				break
			}
			elemSize, ok := sizes.peekDeepSize(elem, 0)
			if !ok {
				allKnown = false
				break
			}
			total = safeAddUint64(total, safeAddUint64(keySize, elemSize))
		}
		if allKnown {
			sizes.recordPtr(res, total)
		}
	}
	return res
}

func bindActivationFrame(frame *interpreter.ExecutionFrame) func() {
	act := evalActivationFromFrame(frame)
	if act == nil {
		return nil
	}
	prev := act.frame
	act.frame = frame
	return func() {
		act.frame = prev
	}
}

type boundedAttr struct {
	interpreter.InterpretableAttribute
	fac           interpreter.AttributeFactory
	limit         uint64
	isConditional bool
	condID        int64
	isTestOnly    bool
}

func (b *boundedAttr) Eval(ctx interpreter.Activation) ref.Val {
	return interpreter.EvalActivation(ctx, b.Exec)
}

func (b *boundedAttr) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	if restore := bindActivationFrame(frame); restore != nil {
		defer restore()
	}
	if b.isConditional {
		deductCost(frame, b.condID, 1)
	}
	v, err := b.InterpretableAttribute.Resolve(frame)
	var res ref.Val
	if err != nil {
		res = types.LabelErrNode(b.ID(), types.WrapErr(err))
	} else if optVal, isOpt := v.(*types.Optional); b.isTestOnly && isOpt {
		res = types.Bool(optVal.HasValue())
	} else {
		chargeAdaptation(frame, b.ID(), b.limit, v)
		res = b.Adapter().NativeToValue(v)
	}
	if !b.isConditional {
		if costs := frame.CostTracker(); costs != nil {
			costs.EvalAttribute(b.ID(), b.isTestOnly, res)
		}
	}
	return res
}

func (b *boundedAttr) Resolve(vars interpreter.Activation) (any, error) {
	if frame, ok := vars.(*interpreter.ExecutionFrame); ok {
		if restore := bindActivationFrame(frame); restore != nil {
			defer restore()
		}
	}
	if b.isConditional {
		if frame, _ := resolveExecutionFrame(vars); frame != nil {
			deductCost(frame, b.condID, 1)
		}
	}
	return b.InterpretableAttribute.Resolve(vars)
}

func (b *boundedAttr) Attr() interpreter.Attribute {
	return &chargingAttr{
		Attribute:     b.InterpretableAttribute.Attr(),
		fac:           b.fac,
		limit:         b.limit,
		isConditional: b.isConditional,
		condID:        b.condID,
	}
}

func (b *boundedAttr) AddQualifier(qual interpreter.Qualifier) (interpreter.Attribute, error) {
	_, err := b.InterpretableAttribute.AddQualifier(wrapQualifier(qual, b.fac, b.limit))
	return b, err
}

type chargingAttr struct {
	interpreter.Attribute
	fac           interpreter.AttributeFactory
	limit         uint64
	isConditional bool
	condID        int64
}

func (a *chargingAttr) AddQualifier(qual interpreter.Qualifier) (interpreter.Attribute, error) {
	_, err := a.Attribute.AddQualifier(wrapQualifier(qual, a.fac, a.limit))
	return a, err
}

func (a *chargingAttr) Resolve(vars interpreter.Activation) (any, error) {
	if frame, ok := vars.(*interpreter.ExecutionFrame); ok {
		if restore := bindActivationFrame(frame); restore != nil {
			defer restore()
		}
	}
	if a.isConditional {
		if frame, _ := resolveExecutionFrame(vars); frame != nil {
			deductCost(frame, a.condID, 1)
		}
	}
	return a.Attribute.Resolve(vars)
}

func wrapQualifier(qual interpreter.Qualifier, fac interpreter.AttributeFactory, limit uint64) interpreter.Qualifier {
	switch q := qual.(type) {
	case *boundedConstQual, *boundedAttrQual, *boundedQual:
		return qual
	case interpreter.ConstantQualifier:
		return &boundedConstQual{ConstantQualifier: q, charge: stringQualifierCharge(q), limit: limit}
	case interpreter.Attribute:
		return &boundedAttrQual{id: q.ID(), attr: q, optional: q.IsOptional(), fac: fac, limit: limit}
	default:
		return &boundedQual{Qualifier: qual, limit: limit}
	}
}

type boundedConstQual struct {
	interpreter.ConstantQualifier
	charge uint64
	limit  uint64
}

func (q *boundedConstQual) Qualify(vars interpreter.Activation, obj any) (any, error) {
	chargeQualifyStep(vars, q.ID(), q.limit, q.charge, obj)
	return q.ConstantQualifier.Qualify(vars, obj)
}

func (q *boundedConstQual) QualifyIfPresent(vars interpreter.Activation, obj any, presenceOnly bool) (any, bool, error) {
	chargeQualifyStep(vars, q.ID(), q.limit, q.charge, obj)
	return q.ConstantQualifier.QualifyIfPresent(vars, obj, presenceOnly)
}

type boundedQual struct {
	interpreter.Qualifier
	limit uint64
}

func (q *boundedQual) Qualify(vars interpreter.Activation, obj any) (any, error) {
	chargeQualifyStep(vars, q.ID(), q.limit, 0, obj)
	return q.Qualifier.Qualify(vars, obj)
}

func (q *boundedQual) QualifyIfPresent(vars interpreter.Activation, obj any, presenceOnly bool) (any, bool, error) {
	chargeQualifyStep(vars, q.ID(), q.limit, 0, obj)
	return q.Qualifier.QualifyIfPresent(vars, obj, presenceOnly)
}

type boundedAttrQual struct {
	id       int64
	attr     interpreter.Attribute
	optional bool
	fac      interpreter.AttributeFactory
	limit    uint64
}

func (q *boundedAttrQual) ID() int64        { return q.id }
func (q *boundedAttrQual) IsOptional() bool { return q.optional }

func (q *boundedAttrQual) resolveQualifier(vars interpreter.Activation) (interpreter.Qualifier, *interpreter.ExecutionFrame, error) {
	frame, unwrapped := resolveExecutionFrame(vars)
	resolveVars := vars
	if frame != nil {
		resolveVars = frame
	}
	val, err := q.attr.Resolve(resolveVars)
	if err != nil {
		return nil, frame, err
	}
	chargeAdaptation(frame, q.id, q.limit, val)
	constQual, err := q.fac.NewQualifier(nil, q.id, val, q.optional)
	if err != nil {
		return nil, frame, err
	}
	charge := stringQualifierCharge(constQual)
	if unwrapped {
		charge = safeAddUint64(charge, 1)
	}
	if charge > 0 {
		deductCost(frame, q.id, charge)
	}
	return constQual, frame, nil
}

func (q *boundedAttrQual) Qualify(vars interpreter.Activation, obj any) (any, error) {
	qual, frame, err := q.resolveQualifier(vars)
	if err != nil {
		return nil, err
	}
	chargeAdaptation(frame, q.id, q.limit, obj)
	return qual.Qualify(vars, obj)
}

func (q *boundedAttrQual) QualifyIfPresent(vars interpreter.Activation, obj any, presenceOnly bool) (any, bool, error) {
	qual, frame, err := q.resolveQualifier(vars)
	if err != nil {
		return nil, false, err
	}
	chargeAdaptation(frame, q.id, q.limit, obj)
	return qual.QualifyIfPresent(vars, obj, presenceOnly)
}

func chargeQualifyStep(vars interpreter.Activation, id int64, limit, keyCharge uint64, obj any) {
	frame, unwrapped := resolveExecutionFrame(vars)
	if frame == nil {
		return
	}
	chargeAdaptation(frame, id, limit, obj)
	total := keyCharge
	if unwrapped {
		total = safeAddUint64(total, 1)
	}
	if total > 0 {
		deductCost(frame, id, total)
	}
}

func stringQualifierCharge(qual interpreter.Qualifier) uint64 {
	if cq, ok := qual.(interpreter.ConstantQualifier); ok {
		if s, isStr := cq.Value().(types.String); isStr && len(s) > 0 {
			return uint64(len(s))
		}
	}
	return 0
}

func labelErr(id int64, val ref.Val) ref.Val {
	if err, ok := val.(*types.Err); ok && err.NodeID() == 0 {
		return types.LabelErrNode(id, err)
	}
	return val
}

type boundedLogical struct {
	id            int64
	isAnd         bool
	skipFirstCost bool
	terms         []interpreter.InterpretableV2
}

func (l *boundedLogical) ID() int64 { return l.id }
func (l *boundedLogical) Eval(ctx interpreter.Activation) ref.Val {
	return interpreter.EvalActivation(ctx, l.Exec)
}

func (l *boundedLogical) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	var err ref.Val
	var unk *types.Unknown
	shortCircuitVal := types.False
	if !l.isAnd {
		shortCircuitVal = types.True
	}
	for i, term := range l.terms {
		if i > 0 || !l.skipFirstCost {
			deductCost(frame, l.id, 1)
		}
		val := term.Exec(frame)
		boolVal, ok := val.(types.Bool)
		if ok && boolVal == shortCircuitVal {
			return shortCircuitVal
		}
		if !ok {
			if unkVal, isUnk := val.(*types.Unknown); isUnk {
				if unk == nil {
					unk = unkVal
				} else {
					unk = types.MergeUnknowns(unk, unkVal)
				}
			} else if err == nil {
				if types.IsError(val) {
					err = val
				} else {
					err = types.MaybeNoSuchOverloadErr(val)
				}
				err = types.LabelErrNode(l.id, err)
			}
		}
	}
	if unk != nil {
		return unk
	}
	if err != nil {
		return err
	}
	if l.isAnd {
		return types.True
	}
	return types.False
}

type boundedChargeStep struct {
	interpreter.InterpretableV2
}

func (s *boundedChargeStep) Eval(ctx interpreter.Activation) ref.Val {
	return interpreter.EvalActivation(ctx, s.Exec)
}

func (s *boundedChargeStep) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	deductCost(frame, s.ID(), 1)
	return s.InterpretableV2.Exec(frame)
}

type logicalCallSpec struct {
	isAnd bool
	lhsID int64
	rhsID int64
}

type astPlanInfo struct {
	logicalCalls       map[int64]logicalCallSpec
	needPlanned        map[int64]bool
	condIDs            map[int64]bool
	testOnlyIDs        map[int64]bool
	compAccuLogicalIDs map[int64]bool
}

func collectASTPlanInfo(checkedAST *ast.AST) astPlanInfo {
	info := astPlanInfo{
		logicalCalls:       make(map[int64]logicalCallSpec),
		needPlanned:        make(map[int64]bool),
		condIDs:            make(map[int64]bool),
		testOnlyIDs:        make(map[int64]bool),
		compAccuLogicalIDs: make(map[int64]bool),
	}
	if checkedAST != nil {
		info.visit(checkedAST.Expr())
	}
	return info
}

func (info *astPlanInfo) visit(e ast.Expr) {
	if e == nil {
		return
	}
	switch e.Kind() {
	case ast.CallKind:
		info.visitCall(e)
	case ast.SelectKind:
		s := e.AsSelect()
		if s.IsTestOnly() {
			info.testOnlyIDs[e.ID()] = true
		}
		info.visit(s.Operand())
	case ast.ListKind:
		for _, el := range e.AsList().Elements() {
			info.visit(el)
		}
	case ast.MapKind:
		for _, entry := range e.AsMap().Entries() {
			me := entry.AsMapEntry()
			info.visit(me.Key())
			info.visit(me.Value())
		}
	case ast.StructKind:
		for _, field := range e.AsStruct().Fields() {
			info.visit(field.AsStructField().Value())
		}
	case ast.ComprehensionKind:
		info.visitComprehension(e.AsComprehension())
	default:
	}
}

func (info *astPlanInfo) visitCall(e ast.Expr) {
	c := e.AsCall()
	if c.Target() != nil {
		info.visit(c.Target())
	}
	for _, arg := range c.Args() {
		info.visit(arg)
	}
	switch c.FunctionName() {
	case operators.LogicalAnd, operators.LogicalOr:
		if args := c.Args(); len(args) == binaryArity {
			lhsID, rhsID := args[0].ID(), args[1].ID()
			info.logicalCalls[e.ID()] = logicalCallSpec{
				isAnd: c.FunctionName() == operators.LogicalAnd,
				lhsID: lhsID,
				rhsID: rhsID,
			}
			info.needPlanned[lhsID] = true
			info.needPlanned[rhsID] = true
		}
	case operators.Conditional:
		info.condIDs[e.ID()] = true
	}
}

func (info *astPlanInfo) visitComprehension(comp ast.ComprehensionExpr) {
	if accu := comp.AccuVar(); strings.HasPrefix(accu, "@") {
		if step := comp.LoopStep(); step != nil && step.Kind() == ast.CallKind {
			sc := step.AsCall()
			if (sc.FunctionName() == operators.LogicalAnd || sc.FunctionName() == operators.LogicalOr) &&
				len(sc.Args()) == binaryArity &&
				sc.Args()[0].Kind() == ast.IdentKind &&
				sc.Args()[0].AsIdent() == accu {
				info.compAccuLogicalIDs[step.ID()] = true
			}
		}
	}
	info.visit(comp.IterRange())
	info.visit(comp.AccuInit())
	info.visit(comp.LoopCondition())
	info.visit(comp.LoopStep())
	info.visit(comp.Result())
}

func appendLogicalTerms(dst []interpreter.InterpretableV2, term interpreter.InterpretableV2, isAnd bool) []interpreter.InterpretableV2 {
	if child, ok := term.(*boundedLogical); ok && child.isAnd == isAnd && !child.skipFirstCost {
		return append(dst, child.terms...)
	}
	return append(dst, term)
}

func planLogicalNode(
	node interpreter.InterpretableV2,
	lc logicalCallSpec,
	planned map[int64]interpreter.InterpretableV2,
	skipFirst bool,
) interpreter.InterpretableV2 {
	lhs, lOK := planned[lc.lhsID]
	rhs, rOK := planned[lc.rhsID]
	if !lOK || !rOK {
		return &boundedChargeStep{InterpretableV2: node}
	}
	terms := make([]interpreter.InterpretableV2, 0, binaryArity)
	if !skipFirst {
		terms = appendLogicalTerms(terms, lhs, lc.isAnd)
	} else {
		terms = append(terms, lhs)
	}
	terms = appendLogicalTerms(terms, rhs, lc.isAnd)
	return &boundedLogical{
		id:            node.ID(),
		isAnd:         lc.isAnd,
		skipFirstCost: skipFirst,
		terms:         terms,
	}
}

func planConstructorNode(ctor interpreter.InterpretableConstructor, adapter types.Adapter, limit uint64) (interpreter.InterpretableV2, error) {
	switch ctor.Type() {
	case types.ListType:
		return &boundedList{
			InterpretableConstructor: ctor,
			elems:                    ctor.InitVals(),
			adapter:                  adapter,
			limit:                    limit,
		}, nil
	case types.MapType:
		initVals := ctor.InitVals()
		if len(initVals)%mapPairArity != 0 {
			return nil, fmt.Errorf("map constructor has odd init value count: %d", len(initVals))
		}
		keys := make([]interpreter.InterpretableV2, 0, len(initVals)/mapPairArity)
		vals := make([]interpreter.InterpretableV2, 0, len(initVals)/mapPairArity)
		for i := 0; i < len(initVals); i += mapPairArity {
			keys = append(keys, initVals[i])
			vals = append(vals, initVals[i+1])
		}
		return &boundedMap{
			InterpretableConstructor: ctor,
			keys:                     keys,
			vals:                     vals,
			adapter:                  adapter,
			limit:                    limit,
		}, nil
	default:
		return ctor, nil
	}
}

func planCallNode(call interpreter.InterpretableCall, limit uint64) interpreter.InterpretableV2 {
	args := call.Args()
	switch len(args) {
	case 1:
		if op := unaryBoundOp(call.Function()); op != nil {
			return &boundedUnary{call: call, arg: args[0], op: op}
		}
	case binaryArity:
		if op := binaryBoundOp(call.Function(), limit); op != nil {
			return &boundedBinary{call: call, lhs: args[0], rhs: args[1], op: op}
		}
	default:
	}
	return call
}

// planAggregateBounds wraps operators, attribute qualifiers, and collection constructors
// so they charge the evaluation's shared cost budget before scanning, copying, or allocating.
func planAggregateBounds(checkedAST *ast.AST, limit uint64, adapter types.Adapter, provider types.Provider) interpreter.InterpretableDecoratorV2 {
	attrFac := interpreter.NewAttributeFactory(nil, adapter, provider)
	info := collectASTPlanInfo(checkedAST)
	planned := make(map[int64]interpreter.InterpretableV2, len(info.needPlanned))
	return func(node interpreter.InterpretableV2) (interpreter.InterpretableV2, error) {
		finish := func(out interpreter.InterpretableV2) (interpreter.InterpretableV2, error) {
			if info.needPlanned[out.ID()] {
				planned[out.ID()] = out
			}
			return out, nil
		}
		if _, already := node.(*boundedAttr); already {
			return finish(node)
		}
		if attr, ok := node.(interpreter.InterpretableAttribute); ok {
			id := node.ID()
			return finish(&boundedAttr{
				InterpretableAttribute: attr,
				fac:                    attrFac,
				limit:                  limit,
				isConditional:          info.condIDs[id],
				condID:                 id,
				isTestOnly:             info.testOnlyIDs[id],
			})
		}
		if lc, ok := info.logicalCalls[node.ID()]; ok {
			return finish(planLogicalNode(node, lc, planned, info.compAccuLogicalIDs[node.ID()]))
		}
		if ctor, ok := node.(interpreter.InterpretableConstructor); ok {
			out, err := planConstructorNode(ctor, adapter, limit)
			if err != nil {
				return nil, err
			}
			return finish(out)
		}
		if call, ok := node.(interpreter.InterpretableCall); ok {
			return finish(planCallNode(call, limit))
		}
		return finish(node)
	}
}

func unaryBoundOp(function string) unaryOp {
	switch function {
	case overloads.Size:
		return boundedSize()
	case overloads.TypeConvertString:
		return boundedConvert(types.StringType)
	case overloads.TypeConvertBytes:
		return boundedConvert(types.BytesType)
	case overloads.TypeConvertInt:
		return boundedConvert(types.IntType)
	case overloads.TypeConvertUint:
		return boundedConvert(types.UintType)
	case overloads.TypeConvertDouble:
		return boundedConvert(types.DoubleType)
	case overloads.TypeConvertBool:
		return boundedConvert(types.BoolType)
	case overloads.TypeConvertDuration:
		return boundedConvert(types.DurationType)
	case overloads.TypeConvertTimestamp:
		return boundedConvert(types.TimestampType)
	default:
		return nil
	}
}

func binaryBoundOp(function string, limit uint64) binaryOp {
	switch function {
	case operators.Add:
		return boundedAdd(limit)
	case operators.Equals:
		return boundedEqual(limit, false)
	case operators.NotEquals:
		return boundedEqual(limit, true)
	case operators.In, operators.OldIn, overloads.DeprecatedIn:
		return boundedIn(limit)
	case operators.Less:
		return boundedCompare(cmpLess)
	case operators.LessEquals:
		return boundedCompare(cmpLessEquals)
	case operators.Greater:
		return boundedCompare(cmpGreater)
	case operators.GreaterEquals:
		return boundedCompare(cmpGreaterEquals)
	case overloads.Contains:
		return boundedContains(limit)
	case overloads.StartsWith:
		return boundedAffix(true)
	case overloads.EndsWith:
		return boundedAffix(false)
	case overloads.TimeGetFullYear, overloads.TimeGetMonth, overloads.TimeGetDayOfYear,
		overloads.TimeGetDayOfMonth, overloads.TimeGetDate, overloads.TimeGetDayOfWeek,
		overloads.TimeGetHours, overloads.TimeGetMinutes, overloads.TimeGetSeconds,
		overloads.TimeGetMilliseconds:
		return boundedTimestampWithTz(function)
	default:
		return nil
	}
}

func boundedAdd(limit uint64) binaryOp {
	return func(frame *interpreter.ExecutionFrame, id int64, lhs, rhs ref.Val) ref.Val {
		switch left := lhs.(type) {
		case traits.Lister:
			right, ok := rhs.(traits.Lister)
			if !ok {
				deductCost(frame, id, 1)
				return types.MaybeNoSuchOverloadErr(rhs)
			}
			return addBoundedLists(frame, id, limit, left, right)
		case types.String:
			right, ok := rhs.(types.String)
			if !ok {
				deductCost(frame, id, 1)
				return types.MaybeNoSuchOverloadErr(rhs)
			}
			deductCost(frame, id, max(1, safeAddUint64(uint64(len(left)), uint64(len(right)))))
			return left.Add(right)
		case types.Bytes:
			right, ok := rhs.(types.Bytes)
			if !ok {
				deductCost(frame, id, 1)
				return types.MaybeNoSuchOverloadErr(rhs)
			}
			deductCost(frame, id, max(1, safeAddUint64(uint64(len(left)), uint64(len(right)))))
			return left.Add(right)
		default:
			deductCost(frame, id, 1)
			adder, ok := lhs.(traits.Adder)
			if !ok {
				return types.MaybeNoSuchOverloadErr(lhs)
			}
			return adder.Add(rhs)
		}
	}
}

func addBoundedLists(frame *interpreter.ExecutionFrame, id int64, limit uint64, left, right traits.Lister) ref.Val {
	lLen, lOK := uintSize(left.Size())
	rLen, rOK := uintSize(right.Size())
	if !lOK || !rOK {
		return exceedBudget(frame, id, limit)
	}
	rem := remainingBudget(frame, limit)
	if lLen > rem || rLen > rem-lLen {
		return exceedBudget(frame, id, limit)
	}
	sizes := evalSizesFromFrame(frame)
	lSize, lSizeOK := sizes.peekDeepSize(left, 0)
	rSize, rSizeOK := sizes.peekDeepSize(right, 0)

	charge := uint64(1)
	if _, isMutable := left.(traits.MutableLister); isMutable {
		charge = max(1, rLen)
	}
	deductCost(frame, id, charge)

	res := left.Add(right)
	if sizes != nil && !types.IsUnknownOrError(res) {
		if lSizeOK && rSizeOK {
			resSize := safeAddUint64(lSize, rSize-1)
			if mut, isMutable := res.(traits.MutableLister); isMutable {
				sizes.recordMutableList(mut, resSize)
			} else {
				sizes.recordPtr(res, resSize)
			}
		} else if mut, isMutable := res.(traits.MutableLister); isMutable {
			sizes.invalidateMutableList(mut)
		}
	}
	return res
}

func boundedEqual(limit uint64, negate bool) binaryOp {
	return func(frame *interpreter.ExecutionFrame, id int64, lhs, rhs ref.Val) ref.Val {
		sizes := evalSizesFromFrame(frame)
		charge, ok := equalCost(frame, sizes, id, limit, lhs, rhs, 0)
		if !ok {
			return types.WrapErr(&BudgetExceededError{})
		}
		deductCost(frame, id, charge)
		eq := evalBoundedEqual(lhs, rhs, 0)
		if !negate {
			return eq
		}
		if types.IsUnknownOrError(eq) {
			return eq
		}
		return types.Bool(eq != types.True)
	}
}

func evalBoundedEqual(lhs, rhs ref.Val, depth int) ref.Val {
	if depth > maxValueDepth {
		return types.WrapErr(&BudgetExceededError{})
	}
	if lOpt, ok := lhs.(*types.Optional); ok {
		rOpt, rOK := rhs.(*types.Optional)
		if !rOK {
			return types.False
		}
		if !lOpt.HasValue() || !rOpt.HasValue() {
			return types.Bool(lOpt.HasValue() == rOpt.HasValue())
		}
		return evalBoundedEqual(lOpt.GetValue(), rOpt.GetValue(), depth+1)
	}
	if _, ok := rhs.(*types.Optional); ok {
		return types.False
	}
	if reflect.TypeOf(rhs) == concatListType {
		if _, isList := lhs.(traits.Lister); !isList {
			return types.False
		}
	}
	if reflect.TypeOf(lhs) == concatListType {
		if _, isList := rhs.(traits.Lister); !isList {
			return types.False
		}
	}
	if canHoldProto(lhs) && !canHoldProto(rhs) {
		if _, isProto := lhs.Value().(proto.Message); isProto {
			return types.False
		}
	}
	if canHoldProto(rhs) && !canHoldProto(lhs) {
		if _, isProto := rhs.Value().(proto.Message); isProto {
			return types.False
		}
	}
	return types.Equal(lhs, rhs)
}

func canHoldProto(val ref.Val) bool {
	switch val.(type) {
	case types.Bool, types.Int, types.Uint, types.Double, types.String, types.Bytes,
		types.Duration, types.Timestamp, types.Null, *types.Type,
		*types.Optional, *types.Err, *types.Unknown,
		traits.Lister, traits.Mapper:
		return false
	default:
		return reflect.TypeOf(val) != concatListType
	}
}

func equalCost(
	frame *interpreter.ExecutionFrame,
	sizes *evalSizes,
	id int64,
	limit uint64,
	lhs, rhs ref.Val,
	depth int,
) (uint64, bool) {
	if depth > maxValueDepth {
		exceedBudget(frame, id, limit)
		return 0, false
	}
	switch l := lhs.(type) {
	case types.String:
		r, ok := rhs.(types.String)
		if !ok || len(l) != len(r) {
			return 1, true
		}
		return max(1, uint64(len(l))), true
	case types.Bytes:
		r, ok := rhs.(types.Bytes)
		if !ok || len(l) != len(r) {
			return 1, true
		}
		return max(1, uint64(len(l))), true
	case *types.Optional:
		r, ok := rhs.(*types.Optional)
		if !ok || !l.HasValue() || !r.HasValue() {
			return 1, true
		}
		inner, ok := equalCost(frame, sizes, id, limit, l.GetValue(), r.GetValue(), depth+1)
		if !ok {
			return 0, false
		}
		return safeAddUint64(1, inner), true
	case traits.Lister:
		r, ok := rhs.(traits.Lister)
		if !ok {
			return 1, true
		}
		return containerEqualCost(frame, sizes, id, limit, lhs, rhs, l, r)
	case traits.Mapper:
		r, ok := rhs.(traits.Mapper)
		if !ok {
			return 1, true
		}
		return containerEqualCost(frame, sizes, id, limit, lhs, rhs, l, r)
	default:
		return protoEqualCost(frame, sizes, id, limit, lhs, rhs)
	}
}

func protoEqualCost(
	frame *interpreter.ExecutionFrame,
	sizes *evalSizes,
	id int64,
	limit uint64,
	lhs, rhs ref.Val,
) (uint64, bool) {
	if !canHoldProto(lhs) || !canHoldProto(rhs) {
		return 1, true
	}
	if _, lProto := lhs.Value().(proto.Message); !lProto {
		return 1, true
	}
	if _, rProto := rhs.Value().(proto.Message); !rProto {
		return 1, true
	}
	ls, ok := sizes.deepSize(frame, id, limit, lhs)
	if !ok {
		return 0, false
	}
	rs, ok := sizes.deepSize(frame, id, limit, rhs)
	if !ok {
		return 0, false
	}
	return max(ls, rs), true
}

func containerEqualCost(
	frame *interpreter.ExecutionFrame,
	sizes *evalSizes,
	id int64,
	limit uint64,
	lVal, rVal ref.Val,
	lhs, rhs traits.Sizer,
) (uint64, bool) {
	ln, lOK := uintSize(lhs.Size())
	rn, rOK := uintSize(rhs.Size())
	if !lOK || !rOK {
		exceedBudget(frame, id, limit)
		return 0, false
	}
	if ln != rn || ln == 0 {
		return 1, true
	}
	ls, ok := sizes.deepSize(frame, id, limit, lVal)
	if !ok {
		return 0, false
	}
	rs, ok := sizes.deepSize(frame, id, limit, rVal)
	if !ok {
		return 0, false
	}
	return max(ls, rs), true
}

func boundedIn(limit uint64) binaryOp {
	return func(frame *interpreter.ExecutionFrame, id int64, needle, haystack ref.Val) ref.Val {
		sizes := evalSizesFromFrame(frame)
		switch hay := haystack.(type) {
		case traits.Mapper:
			needleSize, ok := sizes.deepSize(frame, id, limit, needle)
			if !ok {
				return types.WrapErr(&BudgetExceededError{})
			}
			deductCost(frame, id, needleSize)
			return hay.Contains(needle)
		case traits.Lister:
			n, ok := uintSize(hay.Size())
			if !ok {
				return exceedBudget(frame, id, limit)
			}
			if n == 0 {
				deductCost(frame, id, 1)
				return types.False
			}
			haySize, ok := sizes.deepSize(frame, id, limit, haystack)
			if !ok {
				return types.WrapErr(&BudgetExceededError{})
			}
			charge := haySize
			if !isSimpleNeedle(needle) {
				needleSize, ok := sizes.deepSize(frame, id, limit, needle)
				if !ok {
					return types.WrapErr(&BudgetExceededError{})
				}
				charge = max(haySize, safeMulUint64(n, needleSize))
			}
			deductCost(frame, id, charge)
			return hay.Contains(needle)
		default:
			deductCost(frame, id, 1)
			return types.MaybeNoSuchOverloadErr(haystack)
		}
	}
}

func isSimpleNeedle(val ref.Val) bool {
	switch val.(type) {
	case types.String, types.Bytes, types.Bool, types.Int, types.Uint, types.Double,
		types.Duration, types.Timestamp, types.Null, *types.Type:
		return true
	default:
		return false
	}
}

type compareOp uint8

const (
	cmpLess compareOp = iota
	cmpLessEquals
	cmpGreater
	cmpGreaterEquals
)

func boundedCompare(op compareOp) binaryOp {
	return func(frame *interpreter.ExecutionFrame, id int64, lhs, rhs ref.Val) ref.Val {
		cmp, ok := lhs.(traits.Comparer)
		if !ok {
			deductCost(frame, id, 1)
			return types.MaybeNoSuchOverloadErr(lhs)
		}
		if isNaNDouble(lhs) || isNaNDouble(rhs) {
			deductCost(frame, id, 1)
			return types.False
		}
		deductCost(frame, id, compareCharge(lhs, rhs))
		return evalCompareResult(op, cmp.Compare(rhs))
	}
}

func evalCompareResult(op compareOp, res ref.Val) ref.Val {
	switch op {
	case cmpLess:
		if res == types.IntNegOne {
			return types.True
		}
		if res == types.IntOne || res == types.IntZero {
			return types.False
		}
	case cmpLessEquals:
		if res == types.IntNegOne || res == types.IntZero {
			return types.True
		}
		if res == types.IntOne {
			return types.False
		}
	case cmpGreater:
		if res == types.IntOne {
			return types.True
		}
		if res == types.IntNegOne || res == types.IntZero {
			return types.False
		}
	case cmpGreaterEquals:
		if res == types.IntOne || res == types.IntZero {
			return types.True
		}
		if res == types.IntNegOne {
			return types.False
		}
	}
	return res
}

func compareCharge(lhs, rhs ref.Val) uint64 {
	switch l := lhs.(type) {
	case types.String:
		if r, ok := rhs.(types.String); ok {
			return max(1, uint64(min(len(l), len(r))))
		}
	case types.Bytes:
		if r, ok := rhs.(types.Bytes); ok {
			return max(1, uint64(min(len(l), len(r))))
		}
	}
	return 1
}

func isNaNDouble(val ref.Val) bool {
	d, ok := val.(types.Double)
	return ok && math.IsNaN(float64(d))
}

func boundedContains(limit uint64) binaryOp {
	return func(frame *interpreter.ExecutionFrame, id int64, lhs, rhs ref.Val) ref.Val {
		text, textOK := lhs.(types.String)
		sub, subOK := rhs.(types.String)
		if !textOK {
			deductCost(frame, id, 1)
			return types.MaybeNoSuchOverloadErr(lhs)
		}
		if !subOK {
			deductCost(frame, id, 1)
			return types.MaybeNoSuchOverloadErr(rhs)
		}
		if len(sub) == 0 || len(sub) > len(text) {
			deductCost(frame, id, 1)
			return types.StringContains(text, sub)
		}
		if productExceeds(limit, len(text), len(sub)) {
			return exceedBudget(frame, id, limit)
		}
		lenSum := safeAddUint64(uint64(len(text)), uint64(len(sub)))
		prod := safeMulUint64(uint64(len(text)), uint64(len(sub)))
		scaled := safeAddUint64(prod, containsRoundBias) / containsDivisor
		deductCost(frame, id, max(1, max(lenSum, scaled)))
		return types.StringContains(text, sub)
	}
}

func boundedAffix(starts bool) binaryOp {
	return func(frame *interpreter.ExecutionFrame, id int64, lhs, rhs ref.Val) ref.Val {
		text, textOK := lhs.(types.String)
		affix, affixOK := rhs.(types.String)
		if !textOK {
			deductCost(frame, id, 1)
			return types.MaybeNoSuchOverloadErr(lhs)
		}
		if !affixOK {
			deductCost(frame, id, 1)
			return types.MaybeNoSuchOverloadErr(rhs)
		}
		charge := uint64(1)
		if len(affix) > 0 && len(affix) <= len(text) {
			charge = uint64(len(affix))
		}
		deductCost(frame, id, charge)
		if starts {
			return types.StringStartsWith(text, affix)
		}
		return types.StringEndsWith(text, affix)
	}
}

func boundedSize() unaryOp {
	return func(frame *interpreter.ExecutionFrame, id int64, arg ref.Val) ref.Val {
		if s, ok := arg.(types.String); ok {
			deductCost(frame, id, max(1, uint64(len(s))))
			return types.Int(utf8.RuneCountInString(string(s)))
		}
		deductCost(frame, id, 1)
		sizer, ok := arg.(traits.Sizer)
		if !ok {
			return types.MaybeNoSuchOverloadErr(arg)
		}
		return sizer.Size()
	}
}

func boundedConvert(target ref.Type) unaryOp {
	return func(frame *interpreter.ExecutionFrame, id int64, arg ref.Val) ref.Val {
		switch v := arg.(type) {
		case types.String:
			switch target {
			case types.StringType:
				deductCost(frame, id, 1)
			case types.BoolType:
				deductCost(frame, id, 1)
				if len(v) > maxBoolStringLen {
					return types.NewErr("type conversion error from '%s' to '%s'", types.StringType, types.BoolType)
				}
			default:
				deductCost(frame, id, max(1, uint64(len(v))))
			}
		case types.Bytes:
			if target == types.StringType {
				deductCost(frame, id, max(1, uint64(len(v))))
			} else {
				deductCost(frame, id, 1)
			}
		default:
			deductCost(frame, id, 1)
		}
		return arg.ConvertToType(target)
	}
}

func boundedTimestampWithTz(function string) binaryOp {
	return func(frame *interpreter.ExecutionFrame, id int64, lhs, rhs ref.Val) ref.Val {
		tsVal, tsOK := lhs.(types.Timestamp)
		tzVal, tzOK := rhs.(types.String)
		if !tsOK || !tzOK {
			deductCost(frame, id, 1)
			return types.NoSuchOverloadErr()
		}
		tzStr := string(tzVal)
		deductCost(frame, id, max(1, uint64(len(tzStr))))
		inTZ, err := evalInTimeZone(frame, id, tsVal.Time, tzStr)
		if err != nil {
			return types.NewErrFromString(err.Error())
		}
		return extractTimeField(function, inTZ)
	}
}

func evalInTimeZone(frame *interpreter.ExecutionFrame, id int64, ts time.Time, tzStr string) (time.Time, error) {
	hrStr, minStr, hasColon := strings.Cut(tzStr, ":")
	if !hasColon {
		if tzStr != "" && tzStr != "UTC" && tzStr != "Local" {
			deductCost(frame, id, timezoneLoadCost)
		}
		loc, err := time.LoadLocation(tzStr)
		if err != nil {
			return time.Time{}, err
		}
		return ts.In(loc), nil
	}
	hr, err := strconv.Atoi(hrStr)
	if err != nil {
		return time.Time{}, err
	}
	mins, err := strconv.Atoi(minStr)
	if err != nil {
		return time.Time{}, err
	}
	if hr < -maxTimezoneOffsetHours || hr > maxTimezoneOffsetHours {
		return time.Time{}, fmt.Errorf("timezone offset hours out of range [-23, 23]: %s", tzStr)
	}
	if mins < 0 || mins > maxTimezoneOffsetMinutes {
		return time.Time{}, fmt.Errorf("timezone offset minutes out of range [0, 59]: %s", tzStr)
	}
	var offset int
	if tzStr[0] == '-' {
		offset = hr*minutesPerHour - mins
	} else {
		offset = hr*minutesPerHour + mins
	}
	return ts.In(time.FixedZone("", offset*secondsPerMinute)), nil
}

func extractTimeField(function string, t time.Time) ref.Val {
	switch function {
	case overloads.TimeGetFullYear:
		return types.Int(t.Year())
	case overloads.TimeGetMonth:
		return types.Int(int(t.Month()) - 1)
	case overloads.TimeGetDayOfYear:
		return types.Int(t.YearDay() - 1)
	case overloads.TimeGetDayOfMonth:
		return types.Int(t.Day() - 1)
	case overloads.TimeGetDate:
		return types.Int(t.Day())
	case overloads.TimeGetDayOfWeek:
		return types.Int(t.Weekday())
	case overloads.TimeGetHours:
		return types.Int(t.Hour())
	case overloads.TimeGetMinutes:
		return types.Int(t.Minute())
	case overloads.TimeGetSeconds:
		return types.Int(t.Second())
	case overloads.TimeGetMilliseconds:
		return types.Int(t.Nanosecond() / nanosPerMillisecond)
	default:
		return types.NoSuchOverloadErr()
	}
}

func (s *evalSizes) peekDeepSize(val ref.Val, depth int) (uint64, bool) {
	if depth > maxValueDepth {
		return 0, false
	}
	switch v := val.(type) {
	case types.String:
		return max(1, uint64(len(v))), true
	case types.Bytes:
		return max(1, uint64(len(v))), true
	case types.Bool, types.Int, types.Uint, types.Double,
		types.Duration, types.Timestamp, types.Null,
		*types.Type, *types.Err, *types.Unknown:
		return 1, true
	case *types.Optional:
		if !v.HasValue() {
			return 1, true
		}
		inner, ok := s.peekDeepSize(v.GetValue(), depth+1)
		if !ok {
			return 0, false
		}
		return safeAddUint64(1, inner), true
	case traits.Lister:
		return s.peekListSize(v)
	case traits.Mapper:
		return s.peekMapSize(v)
	default:
		if sz, ok := s.lookupPtr(val); ok {
			return sz, true
		}
		if raw := val.Value(); raw != nil {
			if sz, ok := s.lookupPtr(raw); ok {
				return sz, true
			}
			if _, isProto := raw.(proto.Message); isProto {
				return 0, false
			}
		}
		return 1, true
	}
}

func (s *evalSizes) peekListSize(list traits.Lister) (uint64, bool) {
	n, ok := uintSize(list.Size())
	if !ok {
		return 0, false
	}
	if n == 0 {
		return 1, true
	}
	if sz, ok := s.lookupPtr(list); ok {
		return sz, true
	}
	if reflect.TypeOf(list) == concatListType {
		return 0, false
	}
	raw := list.Value()
	if raw == nil {
		return 0, false
	}
	if isFixedScalarSlice(raw) {
		return safeAddUint64(1, n), true
	}
	if elems, ok := raw.([]ref.Val); ok {
		if len(elems) == 0 {
			return 1, true
		}
		if s == nil || s.sliceSizes == nil {
			return 0, false
		}
		sz, ok := s.sliceSizes[sliceSizeKey{elem: &elems[0], length: len(elems)}]
		return sz, ok
	}
	rv := reflect.ValueOf(raw)
	switch rv.Kind() {
	case reflect.Slice:
		if rv.Len() == 0 {
			return 1, true
		}
		if isFixedScalarKind(rv.Type().Elem().Kind()) {
			return safeAddUint64(1, n), true
		}
		if s == nil || s.sliceSizes == nil {
			return 0, false
		}
		sz, ok := s.sliceSizes[sliceSizeKey{elem: rv.Index(0).Addr().Interface(), length: rv.Len()}]
		return sz, ok
	case reflect.Array:
		if rv.Len() == 0 {
			return 1, true
		}
		if isFixedScalarKind(rv.Type().Elem().Kind()) {
			return safeAddUint64(1, n), true
		}
		return 0, false
	case reflect.Pointer:
		return s.lookupPtr(raw)
	default:
		return 0, false
	}
}

func (s *evalSizes) peekMapSize(entries traits.Mapper) (uint64, bool) {
	n, ok := uintSize(entries.Size())
	if !ok {
		return 0, false
	}
	if n == 0 {
		return 1, true
	}
	if sz, ok := s.lookupPtr(entries); ok {
		return sz, true
	}
	raw := entries.Value()
	if raw == nil {
		return 0, false
	}
	rv := reflect.ValueOf(raw)
	switch rv.Kind() {
	case reflect.Map:
		if isFixedScalarMapType(rv.Type()) {
			return safeAddUint64(1, safeMulUint64(mapPairArity, n)), true
		}
		if s == nil || s.mapSizes == nil {
			return 0, false
		}
		sz, ok := s.mapSizes[mapSizeKey{ptr: rv.Pointer(), typ: rv.Type()}]
		return sz, ok
	case reflect.Pointer:
		return s.lookupPtr(raw)
	default:
		return 0, false
	}
}

func (s *evalSizes) deepSize(frame *interpreter.ExecutionFrame, id int64, limit uint64, val ref.Val) (uint64, bool) {
	if sz, ok := s.peekDeepSize(val, 0); ok {
		return sz, true
	}
	sc := sizeScanner{
		frame: frame,
		id:    id,
		limit: limit,
		sizes: s,
	}
	sz := sc.scan(val, 0)
	if sc.interrupted {
		return 0, false
	}
	if sc.exceeded {
		exceedBudget(frame, id, limit)
		return 0, false
	}
	s.recordDeepSize(val, sz)
	return sz, true
}

type sizeScanner struct {
	frame       *interpreter.ExecutionFrame
	id          int64
	limit       uint64
	sizes       *evalSizes
	workSpent   uint64
	accSize     uint64
	exceeded    bool
	interrupted bool
}

func (sc *sizeScanner) remainingBudget() uint64 {
	if sc.frame != nil && sc.frame.CostTracker() != nil {
		return remainingBudget(sc.frame, sc.limit)
	}
	if sc.workSpent >= sc.limit {
		return 0
	}
	return sc.limit - sc.workSpent
}

func (sc *sizeScanner) remainingSize() uint64 {
	rem := sc.remainingBudget()
	if sc.accSize >= rem {
		return 0
	}
	return rem - sc.accSize
}

func (sc *sizeScanner) chargeStep() bool {
	if 1 > sc.remainingBudget() {
		sc.exceeded = true
		return false
	}
	sc.workSpent = safeAddUint64(sc.workSpent, 1)
	deductCost(sc.frame, sc.id, 1)
	return true
}

func (sc *sizeScanner) accountSize(n uint64) bool {
	if n > sc.remainingSize() {
		sc.exceeded = true
		return false
	}
	sc.accSize = safeAddUint64(sc.accSize, n)
	return true
}

func (sc *sizeScanner) checkInterrupt() bool {
	if sc.frame != nil && sc.frame.CheckInterrupt() {
		sc.interrupted = true
		return true
	}
	return false
}

func (sc *sizeScanner) scan(val ref.Val, depth int) uint64 {
	if sc.exceeded || sc.interrupted {
		return 0
	}
	if depth > maxValueDepth {
		sc.exceeded = true
		return 0
	}
	if sc.checkInterrupt() {
		return 0
	}
	if sz, ok := sc.sizes.peekDeepSize(val, depth); ok {
		if !sc.chargeStep() || !sc.accountSize(sz) {
			return 0
		}
		return sz
	}
	switch v := val.(type) {
	case *types.Optional:
		if !sc.chargeStep() || !sc.accountSize(1) {
			return 0
		}
		if !v.HasValue() {
			return 1
		}
		return safeAddUint64(1, sc.scan(v.GetValue(), depth+1))
	case traits.Lister:
		return sc.scanList(v, depth)
	case traits.Mapper:
		return sc.scanMap(v, depth)
	default:
		if raw := val.Value(); raw != nil {
			if msg, ok := raw.(proto.Message); ok && msg != nil {
				return sc.scanProto(msg.ProtoReflect(), depth)
			}
		}
		if !sc.chargeStep() || !sc.accountSize(1) {
			return 0
		}
		return 1
	}
}

func chargeAdaptation(frame *interpreter.ExecutionFrame, id int64, limit uint64, v any) {
	if frame == nil || v == nil {
		return
	}
	switch v.(type) {
	case ref.Val, bool, int, int64, int32, uint, uint64, uint32, float64, float32, string, []byte, time.Time, time.Duration:
		return
	}
	v = unwrapProtoAdaptationTarget(v)
	if v == nil {
		return
	}
	switch val := v.(type) {
	case json.RawMessage:
		if len(val) > 0 {
			deductCost(frame, id, uint64(len(val)))
		}
	case json.Number:
		if len(val) > 0 {
			deductCost(frame, id, uint64(len(val)))
		}
	case *anypb.Any:
		if val != nil {
			if n := safeAddUint64(uint64(len(val.GetTypeUrl())), uint64(len(val.GetValue()))); n > 0 {
				deductCost(frame, id, n)
			}
		}
	case *dynamicpb.Message:
		chargeDynamicPBAdaptation(frame, id, limit, val)
	default:
		rv := reflect.ValueOf(v)
		if rv.Kind() == reflect.Array && rv.Type().Elem() == byteType && rv.Len() > maxCheapByteArray {
			deductCost(frame, id, uint64(rv.Len()))
		}
	}
}

func unwrapProtoAdaptationTarget(v any) any {
	if pv, ok := v.(protoreflect.Value); ok {
		v = pv.Interface()
		if v == nil {
			return nil
		}
	}
	if pm, ok := v.(protoreflect.Message); ok {
		if !pm.IsValid() {
			return nil
		}
		return pm.Interface()
	}
	return v
}

func chargeDynamicPBAdaptation(frame *interpreter.ExecutionFrame, id int64, limit uint64, val *dynamicpb.Message) {
	if val == nil || !isMergeUnwrappedWKT(string(val.Descriptor().FullName())) {
		return
	}
	sizes := evalSizesFromFrame(frame)
	if sz, ok := sizes.lookupPtr(val); ok {
		deductCost(frame, id, sz)
		return
	}
	sc := sizeScanner{frame: frame, id: id, limit: limit, sizes: sizes}
	sz := sc.scanProto(val.ProtoReflect(), 0)
	// An interrupted scan must stop the evaluation here: returning would let the
	// caller adapt (merge) the whole message after cancellation. Program.Eval
	// reports the context error first.
	if sc.interrupted || sc.exceeded {
		exceedBudget(frame, id, limit)
		return
	}
	if sz > sc.workSpent {
		deductCost(frame, id, sz-sc.workSpent)
	}
}

func isMergeUnwrappedWKT(name string) bool {
	switch name {
	case "google.protobuf.Any",
		"google.protobuf.Duration",
		"google.protobuf.ListValue",
		"google.protobuf.Struct",
		"google.protobuf.Timestamp",
		"google.protobuf.Value":
		return true
	default:
		return false
	}
}

func (sc *sizeScanner) scanList(list traits.Lister, depth int) uint64 {
	n, ok := uintSize(list.Size())
	if !ok || !sc.chargeStep() || !sc.accountSize(1) {
		sc.exceeded = true
		return 0
	}
	if n > sc.remainingSize() {
		sc.exceeded = true
		return 0
	}
	var anyElems []any
	var dynElems reflect.Value
	switch lt := reflect.TypeOf(list); {
	case lt == anySliceListType:
		anyElems, _ = list.Value().([]any)
	case lt == dynamicListType || isSliceListType(lt):
		// Value returns the backing slice without copying for these types.
		rv := reflect.ValueOf(list.Value())
		if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
			dynElems = rv
		}
	}
	total := uint64(1)
	for i := range n {
		if sc.exceeded || sc.interrupted {
			return 0
		}
		if anyElems != nil && i < uint64(len(anyElems)) {
			chargeAdaptation(sc.frame, sc.id, sc.limit, anyElems[i])
		} else if dynElems.IsValid() && i < uint64(dynElems.Len()) {
			chargeAdaptation(sc.frame, sc.id, sc.limit, dynElems.Index(int(i)).Interface())
		}
		elemSize := sc.scan(list.Get(types.Int(i)), depth+1)
		total = safeAddUint64(total, elemSize)
	}
	if sc.exceeded || sc.interrupted {
		return 0
	}
	sc.sizes.recordDeepSize(list, total)
	return total
}

type mapSizeFolder struct {
	scanner *sizeScanner
	adapter types.Adapter
	depth   int
	total   uint64
}

func (f *mapSizeFolder) toVal(raw any) ref.Val {
	if rv, ok := raw.(ref.Val); ok {
		return rv
	}
	if f.adapter != nil {
		return f.adapter.NativeToValue(raw)
	}
	return types.DefaultTypeAdapter.NativeToValue(raw)
}

func (f *mapSizeFolder) FoldEntry(key, val any) bool {
	if f.scanner.exceeded || f.scanner.interrupted {
		return false
	}
	chargeAdaptation(f.scanner.frame, f.scanner.id, f.scanner.limit, key)
	chargeAdaptation(f.scanner.frame, f.scanner.id, f.scanner.limit, val)
	keySize := f.scanner.scan(f.toVal(key), f.depth+1)
	valSize := f.scanner.scan(f.toVal(val), f.depth+1)
	f.total = safeAddUint64(f.total, safeAddUint64(keySize, valSize))
	return !f.scanner.exceeded && !f.scanner.interrupted
}

func (sc *sizeScanner) scanMap(entries traits.Mapper, depth int) uint64 {
	n, ok := uintSize(entries.Size())
	if !ok || !sc.chargeStep() || !sc.accountSize(1) {
		sc.exceeded = true
		return 0
	}
	if safeMulUint64(mapPairArity, n) > sc.remainingSize() {
		sc.exceeded = true
		return 0
	}
	total := uint64(1)
	if foldable, ok := entries.(traits.Foldable); ok {
		adapter, _ := entries.(types.Adapter)
		folder := mapSizeFolder{scanner: sc, adapter: adapter, depth: depth, total: 1}
		foldable.Fold(&folder)
		total = folder.total
	} else {
		it := entries.Iterator()
		for it.HasNext() == types.True {
			if sc.exceeded || sc.interrupted {
				return 0
			}
			key := it.Next()
			keySize := sc.scan(key, depth+1)
			valSize := sc.scan(entries.Get(key), depth+1)
			total = safeAddUint64(total, safeAddUint64(keySize, valSize))
		}
	}
	if sc.exceeded || sc.interrupted {
		return 0
	}
	sc.sizes.recordDeepSize(entries, total)
	return total
}

func (sc *sizeScanner) scanProto(m protoreflect.Message, depth int) uint64 {
	if depth > maxValueDepth {
		sc.exceeded = true
		return 0
	}
	if sc.checkInterrupt() {
		return 0
	}
	if !m.IsValid() {
		if !sc.chargeStep() || !sc.accountSize(1) {
			return 0
		}
		return 1
	}
	unknown := safeAddUint64(1, uint64(len(m.GetUnknown())))
	if !sc.chargeStep() || !sc.accountSize(unknown) {
		return 0
	}
	total := unknown
	m.Range(func(_ protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if sc.exceeded || sc.interrupted {
			return false
		}
		total = safeAddUint64(total, sc.scanProtoValue(v.Interface(), depth+1))
		return !sc.exceeded && !sc.interrupted
	})
	if !sc.exceeded && !sc.interrupted {
		sc.sizes.recordPtr(m.Interface(), total)
	}
	return total
}

func (sc *sizeScanner) scanProtoValue(value any, depth int) uint64 {
	if depth > maxValueDepth {
		sc.exceeded = true
		return 0
	}
	if sc.checkInterrupt() {
		return 0
	}
	switch v := value.(type) {
	case protoreflect.Message:
		return sc.scanProto(v, depth)
	case protoreflect.List:
		return sc.scanProtoList(v, depth)
	case protoreflect.Map:
		return sc.scanProtoMap(v, depth)
	case string:
		sz := max(1, uint64(len(v)))
		if !sc.chargeStep() || !sc.accountSize(sz) {
			return 0
		}
		return sz
	case []byte:
		sz := max(1, uint64(len(v)))
		if !sc.chargeStep() || !sc.accountSize(sz) {
			return 0
		}
		return sz
	default:
		if !sc.chargeStep() || !sc.accountSize(1) {
			return 0
		}
		return 1
	}
}

func (sc *sizeScanner) scanProtoList(v protoreflect.List, depth int) uint64 {
	n := v.Len()
	if n < 0 || !sc.chargeStep() || !sc.accountSize(1) {
		sc.exceeded = true
		return 0
	}
	if uint64(n) > sc.remainingSize() {
		sc.exceeded = true
		return 0
	}
	total := uint64(1)
	for i := range n {
		if sc.exceeded || sc.interrupted {
			return 0
		}
		total = safeAddUint64(total, sc.scanProtoValue(v.Get(i).Interface(), depth+1))
	}
	return total
}

func (sc *sizeScanner) scanProtoMap(v protoreflect.Map, depth int) uint64 {
	n := v.Len()
	if n < 0 || !sc.chargeStep() || !sc.accountSize(1) {
		sc.exceeded = true
		return 0
	}
	if safeMulUint64(mapPairArity, uint64(n)) > sc.remainingSize() {
		sc.exceeded = true
		return 0
	}
	total := uint64(1)
	v.Range(func(k protoreflect.MapKey, item protoreflect.Value) bool {
		if sc.exceeded || sc.interrupted {
			return false
		}
		keySize := sc.scanProtoValue(k.Interface(), depth+1)
		valSize := sc.scanProtoValue(item.Interface(), depth+1)
		total = safeAddUint64(total, safeAddUint64(keySize, valSize))
		return !sc.exceeded && !sc.interrupted
	})
	return total
}

func productExceeds(limit uint64, left, right int) bool {
	if left < 0 || right < 0 {
		return true
	}
	if left == 0 || right == 0 {
		return false
	}
	ulen, rlen := uint64(left), uint64(right)
	return rlen > limit/ulen || ulen*rlen > limit
}

func uintSize(v ref.Val) (uint64, bool) {
	n, ok := v.(types.Int)
	if !ok || n < 0 {
		return 0, false
	}
	return uint64(n), true
}

func safeMulUint64(x, y uint64) uint64 {
	if y != 0 && x > math.MaxUint64/y {
		return math.MaxUint64
	}
	return x * y
}

func isFixedScalarSlice(v any) bool {
	switch v.(type) {
	case []bool, []int, []int8, []int16, []int32, []int64,
		[]uint, []uint8, []uint16, []uint32, []uint64,
		[]float32, []float64:
		return true
	default:
		return false
	}
}
