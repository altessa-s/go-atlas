// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/traits"

	"github.com/altessa-s/go-atlas/expr/celrun"
)

func TestEvalBudget(t *testing.T) {
	t.Parallel()
	runner := newRunner(t, celrun.WithCostLimit(10))
	program := check(t, runner, `xs.all(x, x == 0)`, celrun.Variable{Name: "xs", Type: "list<int>"}).Program
	values := map[string]any{"xs": make([]int64, 100)}
	_, err := program.Eval(t.Context(), values)
	if !errors.Is(err, celrun.ErrBudgetExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Eval error = %v; want only ErrBudgetExceeded", err)
	}
	if _, ok := errors.AsType[*celrun.BudgetExceededError](err); !ok {
		t.Errorf("Eval error = %T; want *BudgetExceededError", err)
	}
	if _, err := program.Eval(t.Context(), nil); err == nil || errors.Is(err, celrun.ErrBudgetExceeded) {
		t.Errorf("Eval without xs = %v; want an ordinary evaluation error", err)
	}
	if got, err := program.Eval(t.Context(), map[string]any{"xs": []int64{}}); err != nil || got != true {
		t.Errorf("Eval after budget error = %v, %v; want true", got, err)
	}
}

func TestEvalCanceled(t *testing.T) {
	t.Parallel()
	program := check(t, newRunner(t), "true").Program
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	for _, ctx := range []context.Context{canceled, expired} {
		_, err := program.Eval(ctx, nil)
		if !errors.Is(err, celrun.ErrBudgetExceeded) || !errors.Is(err, ctx.Err()) {
			t.Errorf("Eval with context error %v: got %v; want budget and context errors", ctx.Err(), err)
		}
	}
}

func TestEvalInterruptedDuringComprehension(t *testing.T) {
	t.Parallel()
	runner := newRunner(t, celrun.WithInterruptCheckFrequency(2))
	program := check(t, runner, `xs.all(x, x == 0)`, celrun.Variable{Name: "xs", Type: "list<int>"}).Program
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	values := make([]int64, 100)
	list := &cancelingList{Lister: types.NewList(types.DefaultTypeAdapter, values), cancel: cancel}
	_, err := program.Eval(ctx, map[string]any{"xs": list})
	if !errors.Is(err, celrun.ErrBudgetExceeded) || !errors.Is(err, context.Canceled) {
		t.Errorf("Eval error = %v; want budget and cancellation errors", err)
	}
	if list.iterations != 2 {
		t.Errorf("comprehension ran %d iterations, want 2", list.iterations)
	}
}

type cancelingList struct {
	traits.Lister
	cancel     context.CancelFunc
	iterations int
}

func (l *cancelingList) Fold(folder traits.Folder) {
	for i := range int(l.Size().(types.Int)) {
		l.iterations++
		if l.iterations == 1 {
			l.cancel()
		}
		if !folder.FoldEntry(types.Int(i), l.Get(types.Int(i))) {
			return
		}
	}
}
