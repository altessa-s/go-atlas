// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"math"
	"reflect"
	"unicode/utf8"

	"cel.dev/cel-go/common/cost"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/overloads"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/interpreter"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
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
	binaryArity       = 2
	mapPairArity      = 2
	containsDivisor   = 100
	containsRoundBias = containsDivisor - 1
	lazyVarsInitCap   = 4
	celrunChargeFn    = "\x00celrun.charge"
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
// size metadata and isolated lazy variable caching.
type evalActivation struct {
	vars  map[string]any
	lazy  map[string]any
	sizes evalSizes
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
	if a.lazy == nil {
		a.lazy = make(map[string]any, lazyVarsInitCap)
	}
	a.lazy[name] = resolved
	return resolved, true
}

func (*evalActivation) Parent() interpreter.Activation { return nil }

func evalSizesFromFrame(frame *interpreter.ExecutionFrame) *evalSizes {
	if frame == nil {
		return nil
	}
	var cur interpreter.Activation = frame
	for cur != nil {
		if act, ok := cur.(*evalActivation); ok {
			return &act.sizes
		}
		if scoped, ok := cur.(interface{ Scope() interpreter.Activation }); ok {
			if act, ok := scoped.Scope().(*evalActivation); ok {
				return &act.sizes
			}
		}
		cur = cur.Parent()
	}
	return nil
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
	limit uint64
}

func (b *boundedList) Eval(ctx interpreter.Activation) ref.Val {
	return interpreter.EvalActivation(ctx, b.Exec)
}

func (b *boundedList) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	if n := len(b.InitVals()); n > cost.ListCreateBaseCost {
		deductCost(frame, b.ID(), uint64(n-cost.ListCreateBaseCost))
	}
	res := b.InterpretableConstructor.Exec(frame)
	if sizes := evalSizesFromFrame(frame); sizes != nil && !types.IsUnknownOrError(res) {
		if list, ok := res.(traits.Lister); ok {
			if elems, ok := list.Value().([]ref.Val); ok {
				total := uint64(1)
				for _, elem := range elems {
					elemSize, ok := sizes.deepSize(frame, b.ID(), b.limit, elem)
					if !ok {
						return types.WrapErr(&BudgetExceededError{})
					}
					total = safeAddUint64(total, elemSize)
				}
				sizes.recordPtr(res, total)
			}
		}
	}
	return res
}

type boundedMap struct {
	interpreter.InterpretableConstructor
	limit uint64
}

func (b *boundedMap) Eval(ctx interpreter.Activation) ref.Val {
	return interpreter.EvalActivation(ctx, b.Exec)
}

func (b *boundedMap) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	if entries := len(b.InitVals()) / mapPairArity; entries > cost.MapCreateBaseCost {
		deductCost(frame, b.ID(), uint64(entries-cost.MapCreateBaseCost))
	}
	res := b.InterpretableConstructor.Exec(frame)
	if sizes := evalSizesFromFrame(frame); sizes != nil && !types.IsUnknownOrError(res) {
		if m, ok := res.(traits.Mapper); ok {
			if entries, ok := m.Value().(map[ref.Val]ref.Val); ok {
				total := uint64(1)
				for key, elem := range entries {
					keySize, ok := sizes.deepSize(frame, b.ID(), b.limit, key)
					if !ok {
						return types.WrapErr(&BudgetExceededError{})
					}
					elemSize, ok := sizes.deepSize(frame, b.ID(), b.limit, elem)
					if !ok {
						return types.WrapErr(&BudgetExceededError{})
					}
					total = safeAddUint64(total, safeAddUint64(keySize, elemSize))
				}
				sizes.recordPtr(res, total)
			}
		}
	}
	return res
}

func labelErr(id int64, val ref.Val) ref.Val {
	if err, ok := val.(*types.Err); ok && err.NodeID() == 0 {
		return types.LabelErrNode(id, err)
	}
	return val
}

// planAggregateBounds wraps operators and collection constructors so they charge
// the evaluation's shared cost budget before scanning, copying, or allocating.
func planAggregateBounds(limit uint64) interpreter.InterpretableDecoratorV2 {
	return func(node interpreter.InterpretableV2) (interpreter.InterpretableV2, error) {
		if ctor, ok := node.(interpreter.InterpretableConstructor); ok {
			switch ctor.Type() {
			case types.ListType:
				return &boundedList{InterpretableConstructor: ctor, limit: limit}, nil
			case types.MapType:
				return &boundedMap{InterpretableConstructor: ctor, limit: limit}, nil
			default:
				return node, nil
			}
		}
		call, ok := node.(interpreter.InterpretableCall)
		if !ok {
			return node, nil
		}
		args := call.Args()
		switch len(args) {
		case 1:
			if op := unaryBoundOp(call.Function()); op != nil {
				return &boundedUnary{call: call, arg: args[0], op: op}, nil
			}
		case binaryArity:
			if op := binaryBoundOp(call.Function(), limit); op != nil {
				return &boundedBinary{call: call, lhs: args[0], rhs: args[1], op: op}, nil
			}
		default:
		}
		return node, nil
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
	if sizes != nil && lSizeOK && rSizeOK && !types.IsUnknownOrError(res) {
		resSize := safeAddUint64(lSize, rSize-1)
		if mut, isMutable := res.(traits.MutableLister); isMutable {
			sizes.recordMutableList(mut, resSize)
		} else {
			sizes.recordPtr(res, resSize)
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
		eq := types.Equal(lhs, rhs)
		if !negate {
			return eq
		}
		return types.Bool(eq != types.True)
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
		return 1, true
	}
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
			needleSize, ok := sizes.deepSize(frame, id, limit, needle)
			if !ok {
				return types.WrapErr(&BudgetExceededError{})
			}
			deductCost(frame, id, max(haySize, safeMulUint64(n, needleSize)))
			return hay.Contains(needle)
		default:
			deductCost(frame, id, 1)
			return types.MaybeNoSuchOverloadErr(haystack)
		}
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
		if isNaNDouble(lhs) || isNaNDouble(rhs) {
			deductCost(frame, id, 1)
			return types.False
		}
		deductCost(frame, id, compareCharge(lhs, rhs))
		cmp, ok := lhs.(traits.Comparer)
		if !ok {
			return types.MaybeNoSuchOverloadErr(lhs)
		}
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
			deductCost(frame, id, max(1, uint64(len(v))))
		case types.Bytes:
			deductCost(frame, id, max(1, uint64(len(v))))
		default:
			deductCost(frame, id, 1)
		}
		return arg.ConvertToType(target)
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
		if s == nil || s.sliceSizes == nil {
			return 0, false
		}
		sz, ok := s.sliceSizes[sliceSizeKey{elem: rv.Index(0).Addr().Interface(), length: rv.Len()}]
		return sz, ok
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
		frame:     frame,
		sizes:     s,
		remaining: remainingBudget(frame, limit),
	}
	sz := sc.scan(val, 0)
	if sc.interrupted {
		return 0, false
	}
	if sc.exceeded {
		exceedBudget(frame, id, limit)
		return 0, false
	}
	if s != nil {
		s.recordPtr(val, sz)
	}
	return sz, true
}

type sizeScanner struct {
	frame       *interpreter.ExecutionFrame
	sizes       *evalSizes
	remaining   uint64
	exceeded    bool
	interrupted bool
}

func (sc *sizeScanner) spend(n uint64) bool {
	if n > sc.remaining {
		sc.exceeded = true
		return false
	}
	sc.remaining -= n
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
		if !sc.spend(sz) {
			return 0
		}
		return sz
	}
	switch v := val.(type) {
	case *types.Optional:
		if !sc.spend(1) {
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
		if !sc.spend(1) {
			return 0
		}
		return 1
	}
}

func (sc *sizeScanner) scanList(list traits.Lister, depth int) uint64 {
	n, ok := uintSize(list.Size())
	if !ok || !sc.spend(1) {
		sc.exceeded = true
		return 0
	}
	total := uint64(1)
	for i := range n {
		if sc.exceeded || sc.interrupted {
			return 0
		}
		elemSize := sc.scan(list.Get(types.Int(i)), depth+1)
		total = safeAddUint64(total, elemSize)
	}
	return total
}

func (sc *sizeScanner) scanMap(entries traits.Mapper, depth int) uint64 {
	n, ok := uintSize(entries.Size())
	if !ok || !sc.spend(1) {
		sc.exceeded = true
		return 0
	}
	_ = n
	total := uint64(1)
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
	unknown := safeAddUint64(1, uint64(len(m.GetUnknown())))
	if !sc.spend(unknown) {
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
		if !sc.spend(1) {
			return 0
		}
		total := uint64(1)
		for i := range v.Len() {
			if sc.exceeded || sc.interrupted {
				return 0
			}
			total = safeAddUint64(total, sc.scanProtoValue(v.Get(i).Interface(), depth+1))
		}
		return total
	case protoreflect.Map:
		if !sc.spend(1) {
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
	case string:
		sz := max(1, uint64(len(v)))
		if !sc.spend(sz) {
			return 0
		}
		return sz
	case []byte:
		sz := max(1, uint64(len(v)))
		if !sc.spend(sz) {
			return 0
		}
		return sz
	default:
		if !sc.spend(1) {
			return 0
		}
		return 1
	}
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
