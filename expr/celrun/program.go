// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"context"
	"errors"
	"fmt"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/interpreter"
)

// ErrBudgetExceeded identifies a cost overrun or context interruption.
var ErrBudgetExceeded = errors.New("CEL evaluation budget exceeded")

// BudgetExceededError reports a cost overrun or a context interruption.
// An interruption also wraps context.Canceled or context.DeadlineExceeded.
type BudgetExceededError struct{ cause error }

// Error describes the exhausted budget.
func (e *BudgetExceededError) Error() string {
	if e.cause != nil {
		return ErrBudgetExceeded.Error() + ": " + e.cause.Error()
	}
	return ErrBudgetExceeded.Error()
}

// Is reports whether target is ErrBudgetExceeded.
func (e *BudgetExceededError) Is(target error) bool { return target == ErrBudgetExceeded }

// Unwrap returns the context error for an interruption.
func (e *BudgetExceededError) Unwrap() error { return e.cause }

// Program is a checked CEL program. It is safe for concurrent evaluations.
type Program struct {
	program   cel.Program
	costLimit uint64
	output    *cel.Type
}

// Eval evaluates the program and returns native Go values. Materializing list
// elements and map entries uses the remaining cost budget. A variable is
// required only when the program reads it.
func (p *Program) Eval(ctx context.Context, values map[string]any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, &BudgetExceededError{cause: err}
	}
	result, details, err := p.program.ContextEval(ctx, values)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, &BudgetExceededError{cause: ctxErr}
	}
	if err != nil {
		if canceled, ok := errors.AsType[interpreter.EvalCancelledError](err); ok && canceled.Cause == interpreter.CostLimitExceeded {
			return nil, &BudgetExceededError{}
		}
		return nil, err
	}
	// CostLimit enables cost tracking and stops evaluation above the limit.
	remaining := p.costLimit - *details.ActualCost()
	value, err := nativeValue(ctx, result, p.output, &remaining)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, &BudgetExceededError{cause: ctxErr}
	}
	if err != nil {
		return nil, err
	}
	return value, nil
}

func nativeValue(ctx context.Context, value ref.Val, typ *cel.Type, remaining *uint64) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, &BudgetExceededError{cause: err}
	}
	switch v := value.(type) {
	case types.Bool, types.Int, types.Uint, types.Double, types.String, types.Bytes, types.Timestamp, types.Duration:
		return v.Value(), nil
	case types.Null:
		return nil, nil //nolint:nilnil // CEL null is a successful result.
	case traits.Lister:
		elem := cel.DynType
		if typ.Kind() == types.ListKind {
			elem = typ.Parameters()[0]
		}
		switch elem.Kind() {
		case types.StringKind:
			return nativeList[string](ctx, v, elem, remaining)
		case types.IntKind:
			return nativeList[int64](ctx, v, elem, remaining)
		case types.DoubleKind:
			return nativeList[float64](ctx, v, elem, remaining)
		default:
			return nativeList[any](ctx, v, elem, remaining)
		}
	case traits.Mapper:
		elem := cel.DynType
		if typ.Kind() == types.MapKind {
			elem = typ.Parameters()[1]
		}
		return nativeMap(ctx, v, elem, remaining)
	case *types.Err:
		return nil, v
	default:
		return nil, fmt.Errorf("unsupported CEL result value %T", value)
	}
}

func nativeList[T any](ctx context.Context, list traits.Lister, elem *cel.Type, remaining *uint64) ([]T, error) {
	size, err := reserveEntries(list.Size(), remaining)
	if err != nil {
		return nil, err
	}
	values := make([]T, size)
	for i := range size {
		value, err := nativeValue(ctx, list.Get(i), elem, remaining)
		if err != nil {
			return nil, err
		}
		var zero T
		if value == nil && any(zero) == nil {
			continue
		}
		element, ok := value.(T)
		if !ok {
			return nil, fmt.Errorf("CEL list element has type %T, expected %s", value, elem)
		}
		values[i] = element
	}
	return values, nil
}

func nativeMap(ctx context.Context, mapping traits.Mapper, elem *cel.Type, remaining *uint64) (map[string]any, error) {
	size, err := reserveEntries(mapping.Size(), remaining)
	if err != nil {
		return nil, err
	}
	values := make(map[string]any, size)
	iter := mapping.Iterator()
	for range size {
		key, ok := iter.Next().(types.String)
		if !ok {
			return nil, errors.New("CEL result map requires string keys")
		}
		value, err := nativeValue(ctx, mapping.Get(key), elem, remaining)
		if err != nil {
			return nil, err
		}
		values[string(key)] = value
	}
	return values, nil
}

func reserveEntries(size ref.Val, remaining *uint64) (types.Int, error) {
	n, ok := size.(types.Int)
	if !ok || n < 0 || uint64(n) > *remaining {
		return 0, &BudgetExceededError{}
	}
	*remaining -= uint64(n)
	return n, nil
}
