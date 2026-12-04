// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"reflect"

	"cel.dev/cel-go/common/functions"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/overloads"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/interpreter"
)

// binaryArity is the argument count of the operators this decorator replaces.
const binaryArity = 2

// planAggregateBounds rejects list, string, and bytes concatenation whose
// combined size exceeds the evaluation cost limit, and rejects comparisons
// and containment scans whose nested traversal would exceed that limit.
// List concatenation itself costs one unit, so a tree of concatenations can
// otherwise be scanned by == or != before the cost limit is enforced.
func planAggregateBounds(limit uint64) interpreter.InterpretableDecoratorV2 {
	return func(node interpreter.InterpretableV2) (interpreter.InterpretableV2, error) {
		call, ok := node.(interpreter.InterpretableCall)
		if !ok || len(call.Args()) != 2 {
			return node, nil
		}
		var impl functions.FunctionOp
		switch call.OverloadID() {
		case overloads.AddList, overloads.AddString, overloads.AddBytes:
			impl = boundedAdd(limit)
		case overloads.Equals:
			impl = boundedEqual(limit, false)
		case overloads.NotEquals:
			impl = boundedEqual(limit, true)
		case overloads.InList, overloads.InMap:
			impl = boundedIn(limit)
		case overloads.ContainsString:
			impl = boundedContains(limit)
		case "":
			switch call.Function() {
			case operators.Add:
				impl = boundedAdd(limit)
			case operators.Equals:
				impl = boundedEqual(limit, false)
			case operators.NotEquals:
				impl = boundedEqual(limit, true)
			case operators.In:
				impl = boundedIn(limit)
			default:
				return node, nil
			}
		default:
			return node, nil
		}
		return interpreter.NewCall(call.ID(), call.Function(), call.OverloadID(), call.Args(), impl), nil
	}
}

func boundedAdd(limit uint64) functions.FunctionOp {
	return func(args ...ref.Val) ref.Val {
		if len(args) != binaryArity {
			return types.NoSuchOverloadErr()
		}
		lhs, rhs := args[0], args[1]
		switch left := lhs.(type) {
		case traits.Lister:
			right, ok := rhs.(traits.Lister)
			if !ok {
				return types.MaybeNoSuchOverloadErr(rhs)
			}
			if sizesExceed(limit, left.Size(), right.Size()) {
				return types.WrapErr(&BudgetExceededError{})
			}
		case types.String:
			right, ok := rhs.(types.String)
			if !ok {
				return types.MaybeNoSuchOverloadErr(rhs)
			}
			if lengthsExceed(limit, len(left), len(right)) {
				return types.WrapErr(&BudgetExceededError{})
			}
		case types.Bytes:
			right, ok := rhs.(types.Bytes)
			if !ok {
				return types.MaybeNoSuchOverloadErr(rhs)
			}
			if lengthsExceed(limit, len(left), len(right)) {
				return types.WrapErr(&BudgetExceededError{})
			}
		}
		adder, ok := lhs.(traits.Adder)
		if !ok {
			return types.MaybeNoSuchOverloadErr(lhs)
		}
		return adder.Add(rhs)
	}
}

func boundedEqual(limit uint64, negate bool) functions.FunctionOp {
	return func(args ...ref.Val) ref.Val {
		if len(args) != binaryArity {
			return types.NoSuchOverloadErr()
		}
		if _, over := scanCost(args[0], limit, 0); over {
			return types.WrapErr(&BudgetExceededError{})
		}
		if _, over := scanCost(args[1], limit, 0); over {
			return types.WrapErr(&BudgetExceededError{})
		}
		eq := types.Equal(args[0], args[1])
		if !negate {
			return eq
		}
		return types.Bool(eq != types.True)
	}
}

func boundedIn(limit uint64) functions.FunctionOp {
	return func(args ...ref.Val) ref.Val {
		if len(args) != binaryArity {
			return types.NoSuchOverloadErr()
		}
		if containmentExceeds(limit, args[0], args[1]) {
			return types.WrapErr(&BudgetExceededError{})
		}
		haystack, ok := args[1].(traits.Container)
		if !ok {
			return types.MaybeNoSuchOverloadErr(args[1])
		}
		return haystack.Contains(args[0])
	}
}

func boundedContains(limit uint64) functions.FunctionOp {
	return func(args ...ref.Val) ref.Val {
		if len(args) != binaryArity {
			return types.NoSuchOverloadErr()
		}
		text, textOK := args[0].(types.String)
		sub, subOK := args[1].(types.String)
		if !textOK || !subOK {
			return types.MaybeNoSuchOverloadErr(args[0])
		}
		if productExceeds(limit, len(text), len(sub)) {
			return types.WrapErr(&BudgetExceededError{})
		}
		return types.StringContains(args[0], args[1])
	}
}

func sizesExceed(limit uint64, sizes ...ref.Val) bool {
	var sum uint64
	for _, size := range sizes {
		n, ok := uintSize(size)
		if !ok || n > limit || sum > limit-n {
			return true
		}
		sum += n
	}
	return false
}

func lengthsExceed(limit uint64, lengths ...int) bool {
	var sum uint64
	for _, n := range lengths {
		if n < 0 {
			return true
		}
		un := uint64(n)
		if un > limit || sum > limit-un {
			return true
		}
		sum += un
	}
	return false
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

// scanCost estimates a full comparison of val. over is set when that comparison
// cannot be kept within limit. A native scalar list does not set over by itself:
// its length is the comparison cost, and the caller sums nested lengths.
func scanCost(val ref.Val, limit uint64, depth int) (uint64, bool) {
	if depth > maxValueDepth {
		return 0, true
	}
	switch v := val.(type) {
	case types.String:
		return uint64(len(v)), false
	case types.Bytes:
		return uint64(len(v)), false
	case *types.Optional:
		if !v.HasValue() {
			return 1, false
		}
		return scanCost(v.GetValue(), limit, depth+1)
	case traits.Lister:
		return listScanCost(v, limit, depth)
	case traits.Mapper:
		return mapScanCost(v, limit, depth)
	default:
		return 1, false
	}
}

func listScanCost(list traits.Lister, limit uint64, depth int) (uint64, bool) {
	n, ok := uintSize(list.Size())
	if !ok {
		return 0, true
	}
	if scalarNativeList(list) {
		return n, false
	}
	if n > limit {
		return 0, true
	}
	var sum uint64
	for i := range n {
		cost, over := scanCost(list.Get(types.Int(i)), limit, depth+1)
		if over || cost > limit || sum > limit-cost {
			return 0, true
		}
		sum += cost
	}
	return sum, false
}

func mapScanCost(entries traits.Mapper, limit uint64, depth int) (uint64, bool) {
	n, ok := uintSize(entries.Size())
	if !ok || n > limit {
		return 0, true
	}
	if scalarNativeMap(entries) {
		return n, false
	}
	var sum uint64
	it := entries.Iterator()
	for it.HasNext() == types.True {
		key := it.Next()
		keyCost, over := scanCost(key, limit, depth+1)
		if over || keyCost > limit || sum > limit-keyCost {
			return 0, true
		}
		sum += keyCost
		valueCost, over := scanCost(entries.Get(key), limit, depth+1)
		if over || valueCost > limit || sum > limit-valueCost {
			return 0, true
		}
		sum += valueCost
	}
	return sum, false
}

func containmentExceeds(limit uint64, needle, haystack ref.Val) bool {
	switch hay := haystack.(type) {
	case traits.Lister:
		n, ok := uintSize(hay.Size())
		if !ok || n > limit {
			return true
		}
		if scalarNativeList(hay) {
			return false
		}
		needleCost, over := scanCost(needle, limit, 0)
		if over {
			return true
		}
		var sum uint64
		for i := range n {
			cost, over := scanCost(hay.Get(types.Int(i)), limit, 1)
			if over {
				return true
			}
			if needleCost > cost {
				cost = needleCost
			}
			if cost > limit || sum > limit-cost {
				return true
			}
			sum += cost
		}
		return false
	case traits.Mapper:
		_, over := mapScanCost(hay, limit, 0)
		return over
	default:
		return false
	}
}

func scalarNativeList(list traits.Lister) bool {
	if reflect.TypeOf(list) == concatListType {
		return false
	}
	switch list.Value().(type) {
	case []bool, []int, []int8, []int16, []int32, []int64,
		[]uint, []uint8, []uint16, []uint32, []uint64,
		[]float32, []float64, []string:
		return true
	default:
		return false
	}
}

func scalarNativeMap(entries traits.Mapper) bool {
	switch entries.Value().(type) {
	case map[string]string, map[string]bool, map[string]int, map[string]int64,
		map[string]float64, map[string][]byte, map[int64]string, map[int64]int64:
		return true
	default:
		return false
	}
}
