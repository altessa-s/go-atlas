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

// ErrUnsupportedInput reports a variable value whose kind celrun does not accept.
// Accepted: nil, bool, integers, floats, strings, time.Time, time.Duration, []byte,
// and slices, arrays (up to 1024 bytes) and maps (string, integer or bool keys) of
// accepted values, where every defined type must have no exported methods; and, as a
// top-level variable only, a CEL value or a lazy func() any / func() ref.Val. A CEL
// value is trusted: its adaptation cost belongs to the application. Pointers,
// structs, protobuf and protoreflect values, json.RawMessage, json.Number and a CEL
// value nested in a container are rejected.
var ErrUnsupportedInput = errors.New("CEL input kind is not supported")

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
	act := &evalActivation{ctx: ctx}
	input := valueBudget{ctx: ctx, remaining: p.inputLimit, sizes: &act.sizes}
	// Admission walks the bindings one entry at a time and moves every admitted entry into the
	// evaluation's own map. The count of live entries is charged first, so the copy is bounded by the
	// input limit and not by the capacity of the caller's map. A callback is application code that
	// may update the caller's map: the evaluation reads this snapshot, so a binding admitted here is
	// the binding that is read. Values reachable from a binding (nested slices and maps) are shared
	// with the caller and must not be modified during Eval. The root map itself is never registered
	// as a sized value: nothing evaluates it and it is not retained.
	if err := input.charge(len(values)); err != nil {
		return nil, err
	}
	act.vars = make(map[string]any, len(values))
	for name, v := range values {
		if err := input.charge(len(name)); err != nil {
			return nil, err
		}
		if _, err := input.checkInput(reflect.ValueOf(v), topLevelDepth); err != nil {
			return nil, err
		}
		act.vars[name] = v
	}

	result, details, err := p.program.ContextEval(ctx, act)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, &BudgetExceededError{cause: ctxErr}
	}
	// A lazy value that failed admission is an error of the whole evaluation even
	// if the expression absorbed it (for example `x || y`).
	if act.admitErr != nil {
		return nil, act.admitErr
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
	budget valueBudget
}

// normalizeResult returns a replacement only when the result contains a lazy
// concatenation. Keep native inputs and the existing CEL collection representations.
func (b *resultBudget) normalizeResult(value ref.Val, depth int) (ref.Val, error) {
	if depth > maxValueDepth {
		return nil, &BudgetExceededError{}
	}
	switch v := value.(type) {
	case *types.Optional:
		if !v.HasValue() {
			return nil, nil //nolint:nilnil // A nil replacement keeps the original value.
		}
		inner, err := b.normalizeResult(v.GetValue(), depth+1)
		if err != nil || inner == nil {
			return nil, err
		}
		return types.OptionalOf(inner), nil
	case traits.Lister:
		if reflect.TypeOf(v) == concatListType {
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
		newKey, err := b.normalizeResult(key, depth+1)
		if err != nil {
			return nil, err
		}
		newElement, err := b.normalizeResult(element, depth+1)
		if err != nil {
			return nil, err
		}
		if newKey == nil && newElement == nil {
			continue
		}
		if replacement == nil {
			replacement = maps.Clone(entries)
		}
		if newKey != nil {
			delete(replacement, key)
			key = newKey
		}
		if newElement != nil {
			replacement[key] = newElement
		} else {
			replacement[key] = element
		}
	}
	if replacement == nil {
		return nil, nil //nolint:nilnil // A nil replacement keeps the original collection.
	}
	return types.NewRefValMap(types.DefaultTypeAdapter, replacement), nil
}
