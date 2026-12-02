// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"context"
	"errors"

	"cel.dev/cel-go/cel"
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
type Program struct{ program cel.Program }

// Eval evaluates the program with the given values and returns the CEL value's
// native representation. A variable is required only when the program reads it.
func (p *Program) Eval(ctx context.Context, values map[string]any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, &BudgetExceededError{cause: err}
	}
	result, _, err := p.program.ContextEval(ctx, values)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, &BudgetExceededError{cause: ctxErr}
	}
	if err != nil {
		if canceled, ok := errors.AsType[interpreter.EvalCancelledError](err); ok && canceled.Cause == interpreter.CostLimitExceeded {
			return nil, &BudgetExceededError{}
		}
		return nil, err
	}
	return result.Value(), nil
}
