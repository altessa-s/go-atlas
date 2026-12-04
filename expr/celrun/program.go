// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/interpreter"
)

// ErrBudgetExceeded identifies a resource limit overrun or context interruption.
var ErrBudgetExceeded = errors.New("CEL evaluation budget exceeded")

// BudgetExceededError reports a resource limit overrun or a context interruption.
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
	program    cel.Program
	costLimit  uint64
	inputLimit uint64
}

// Eval evaluates the program with a non-nil context and returns the CEL value's
// native representation. Inspecting CEL collections and copying lazy concatenations
// uses the remaining cost budget. A variable is required only when the program reads it.
func (p *Program) Eval(ctx context.Context, values map[string]any) (value any, evalErr error) {
	defer func() {
		if recover() != nil {
			value, evalErr = nil, errors.New("CEL evaluation failed internally")
		}
	}()
	if ctx == nil {
		return nil, errors.New("CEL evaluation requires a context")
	}
	input := valueBudget{ctx: ctx, remaining: p.inputLimit}
	if err := input.checkInput(reflect.ValueOf(values), 0); err != nil {
		return nil, err
	}

	result, details, err := p.program.ContextEval(ctx, values)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, &BudgetExceededError{cause: ctxErr}
	}
	if err != nil {
		if canceled, ok := errors.AsType[interpreter.EvalCancelledError](err); ok && canceled.Cause == interpreter.CostLimitExceeded {
			return nil, &BudgetExceededError{}
		}
		// cel-go formats recovered panic values into plain internal errors.
		if _, celError := errors.AsType[*types.Err](err); !celError && strings.HasPrefix(err.Error(), "internal error: ") {
			return nil, errors.New("CEL evaluation failed internally")
		}
		return nil, err
	}
	// CostLimit enables cost tracking and stops evaluation above the limit.
	output := resultBudget{budget: valueBudget{ctx: ctx, remaining: p.costLimit - *details.ActualCost()}}
	if replacement, err := output.normalizeResult(result, 0); err != nil {
		return nil, err
	} else if replacement != nil {
		result = replacement
	}
	value = result.Value()
	if err := output.budget.charge(0); err != nil {
		return nil, err
	}
	return value, nil
}

// cel-go's lazy concatenation type is unexported. Identify it without calling
// Value, which copies its elements. Other CEL lists retain their native values.
var concatListType = func() reflect.Type {
	list := types.NewRefValList(types.DefaultTypeAdapter, []ref.Val{types.IntZero})
	return reflect.TypeOf(list.Add(list))
}()

type resultBudget struct {
	budget       valueBudget
	rejectConcat bool
}

// boundedObjectProvider checks fields before the CEL provider converts them to
// protobuf values. Conversion can otherwise force a lazy concatenation during
// evaluation, outside the result walk and before CEL charges for the object.
type boundedObjectProvider struct {
	types.Provider
	limit uint64
}

func (p boundedObjectProvider) NewValue(name string, fields map[string]ref.Val) ref.Val {
	budget := resultBudget{
		budget:       valueBudget{ctx: context.Background(), remaining: p.limit},
		rejectConcat: true,
	}
	for _, field := range fields {
		if _, err := budget.normalizeResult(field, 0); err != nil {
			return types.WrapErr(err)
		}
	}
	return p.Provider.NewValue(name, fields)
}

// normalizeResult returns a replacement only when the result contains a lazy
// concatenation. Keep native inputs and the existing CEL collection representations.
func (b *resultBudget) normalizeResult(value ref.Val, depth int) (ref.Val, error) {
	if depth > maxValueDepth {
		return nil, &BudgetExceededError{}
	}
	switch v := value.(type) {
	case traits.Lister:
		if reflect.TypeOf(v) == concatListType {
			if b.rejectConcat {
				return nil, &BudgetExceededError{}
			}
			return b.materializeConcat(v, depth)
		}
		if list, ok := v.Value().([]ref.Val); ok {
			return b.normalizeList(list, depth)
		}
	case traits.Mapper:
		if entries, ok := v.Value().(map[ref.Val]ref.Val); ok {
			return b.normalizeMap(entries, depth)
		}
	}
	return nil, nil //nolint:nilnil // A nil replacement keeps the original value.
}

func (b *resultBudget) materializeConcat(list traits.Lister, depth int) (ref.Val, error) {
	size, ok := list.Size().(types.Int)
	if !ok || size < 0 || uint64(size) > uint64(^uint(0)>>1) {
		return nil, &BudgetExceededError{}
	}
	if err := b.budget.charge(int(size)); err != nil {
		return nil, err
	}
	values := make([]ref.Val, size)
	for i := range size {
		if err := b.budget.charge(0); err != nil {
			return nil, err
		}
		value := list.Get(i)
		replacement, err := b.normalizeResult(value, depth+1)
		if err != nil {
			return nil, err
		}
		if replacement != nil {
			value = replacement
		}
		values[i] = value
	}
	return types.NewRefValList(types.DefaultTypeAdapter, values), nil
}

func (b *resultBudget) normalizeList(list []ref.Val, depth int) (ref.Val, error) {
	if err := b.budget.charge(len(list)); err != nil {
		return nil, err
	}
	var replacement []ref.Val
	for i, element := range list {
		if err := b.budget.charge(0); err != nil {
			return nil, err
		}
		value, err := b.normalizeResult(element, depth+1)
		if err != nil {
			return nil, err
		}
		if value != nil {
			if replacement == nil {
				replacement = slices.Clone(list)
			}
			replacement[i] = value
		}
	}
	if replacement == nil {
		return nil, nil //nolint:nilnil // A nil replacement keeps the original collection.
	}
	return types.NewRefValList(types.DefaultTypeAdapter, replacement), nil
}

func (b *resultBudget) normalizeMap(entries map[ref.Val]ref.Val, depth int) (ref.Val, error) {
	if err := b.budget.charge(len(entries)); err != nil {
		return nil, err
	}
	var replacement map[ref.Val]ref.Val
	for key, element := range entries {
		if err := b.budget.charge(0); err != nil {
			return nil, err
		}
		value, err := b.normalizeResult(element, depth+1)
		if err != nil {
			return nil, err
		}
		if value != nil {
			if replacement == nil {
				replacement = maps.Clone(entries)
			}
			replacement[key] = value
		}
	}
	if replacement == nil {
		return nil, nil //nolint:nilnil // A nil replacement keeps the original collection.
	}
	return types.NewRefValMap(types.DefaultTypeAdapter, replacement), nil
}
