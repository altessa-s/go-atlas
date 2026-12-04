// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"github.com/altessa-s/go-atlas/expr/celrun"

	"google.golang.org/protobuf/types/known/structpb"
)

const largeRegexSeed = "(a{100}b{100}c{100}d{100}e{100}f{100}){10}"

func TestRegexProgramBound(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	limits := celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3}
	const pattern = largeRegexSeed
	for _, expr := range []string{fmt.Sprintf("matches('', %q)", pattern), fmt.Sprintf("''.matches(%q)", pattern)} {
		checked, err := runner.Check(nil, expr, limits)
		if err != nil || len(checked.Issues) != 1 || checked.Program != nil {
			t.Errorf("Check(%s) = %+v, %v; want one issue", expr, checked, err)
		}
	}
	for _, expr := range []string{"matches('', p)", "''.matches(p)", "''.matches(p + '')"} {
		program := check(t, runner, expr, celrun.Variable{Name: "p", Type: "string"}).Program
		if got, err := program.Eval(t.Context(), map[string]any{"p": pattern}); got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Errorf("Eval(%s) = %v, %v; want budget error", expr, got, err)
		}
	}
}

func TestRegexInvalidNestedRepeat(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	const pattern = "((a{100}){100}){100}"
	checked, err := runner.Check(nil, fmt.Sprintf("''.matches(%q)", pattern), celrun.Limits{MaxCodePoints: 100, MaxRecursion: 64, MaxNesting: 3})
	if err != nil || checked.Program != nil || len(checked.Issues) != 1 || checked.Issues[0].Message != "invalid matches argument" {
		t.Fatalf("Check = %+v, %v; want an invalid pattern diagnostic", checked, err)
	}
}

func TestRegexLiteralCompiledOnce(t *testing.T) {
	runner := newRunner(t)
	literal := check(t, runner, "'a'.matches('a{1,64}')").Program
	dynamic := check(t, runner, "'a'.matches(p)", celrun.Variable{Name: "p", Type: "string"}).Program
	values := map[string]any{"p": "a{1,64}"}
	allocs := func(program *celrun.Program) float64 {
		return testing.AllocsPerRun(20, func() {
			if got, err := program.Eval(t.Context(), values); err != nil || got != true {
				t.Fatalf("Eval = %v, %v; want true", got, err)
			}
		})
	}
	if a, b := allocs(literal), allocs(dynamic); a+10 >= b {
		t.Errorf("literal allocs = %g, dynamic allocs = %g; want literal to avoid regex compilation", a, b)
	}
}

func TestNestedConcatBudget(t *testing.T) {
	t.Parallel()
	runner := newRunner(t, celrun.WithCostLimit(100))
	values := map[string]any{"xs": make([]int64, 64)}
	for _, expr := range []string{"[xs + xs]", "{'k': xs + xs}", "[{'k': [xs + xs]}]", "[xs + xs, xs + xs]"} {
		program := check(t, runner, expr, celrun.Variable{Name: "xs", Type: "list<int>"}).Program
		if got, err := program.Eval(t.Context(), values); got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Errorf("Eval(%s) returned %T, %v; want budget error", expr, got, err)
		}
	}
}

func TestInputBounds(t *testing.T) {
	t.Parallel()
	program := check(t, newRunner(t, celrun.WithCostLimit(10)), "true").Program
	for _, input := range []any{
		strings.Repeat("a", 1<<17),
		make([]byte, 1<<17),
		make([]int64, 1<<17),
		map[string]any{"nested": strings.Repeat("a", 1<<17)},
	} {
		if got, err := program.Eval(t.Context(), map[string]any{"unused": input}); got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Errorf("Eval with %T = %v, %v; want budget error before evaluation", input, got, err)
		}
	}
}

func TestIssueMessageBound(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	limits := celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3}
	for _, expression := range []string{strings.Repeat("x", 2000), "true " + fmt.Sprintf("%q", strings.Repeat("😀", 1000))} {
		checked, err := runner.Check(nil, expression, limits)
		if err != nil || len(checked.Issues) == 0 {
			t.Fatalf("Check = %d issues, %v; want issues", len(checked.Issues), err)
		}
		for _, issue := range checked.Issues {
			if len(issue.Message) > 512 || !utf8.ValidString(issue.Message) || !strings.HasSuffix(issue.Message, "...") {
				t.Errorf("diagnostic has %d bytes; want bounded UTF-8 with truncation marker", len(issue.Message))
			}
		}
	}
}

type panicValue struct{ ref.Val }

func (panicValue) Value() any { panic("private panic detail") }

func TestEvalPanicBoundary(t *testing.T) {
	t.Parallel()
	program := check(t, newRunner(t), "value", celrun.Variable{Name: "value", Type: "dyn"}).Program
	for _, tt := range []struct {
		name string
		ctx  context.Context
		val  any
	}{
		{"nil context", nil, 1},
		{"result access", t.Context(), panicValue{types.Int(1)}},
		{"lazy binding", t.Context(), func() any { panic("private panic detail") }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() != nil {
					t.Error("Eval let a panic escape")
				}
			}()
			got, err := program.Eval(tt.ctx, map[string]any{"value": tt.val})
			if got != nil || err == nil || strings.Contains(err.Error(), "private panic detail") {
				t.Errorf("Eval = %v, %v; want a sanitized error", got, err)
			}
		})
	}
}

func TestInputBoundsBeforeExecution(t *testing.T) {
	t.Parallel()
	program := check(t, newRunner(t, celrun.WithInputLimit(32)), "marker", celrun.Variable{Name: "marker", Type: "bool"}).Program
	type text string
	large := text(strings.Repeat("a", 32))
	cycle := make(map[string]any)
	cycle["self"] = cycle
	for _, input := range []any{
		&large,
		[]any{"abcdefgh", "ijklmnop", "qrstuvwx"},
		map[string]bool{strings.Repeat("a", 32): true},
		structpb.NewStringValue(string(large)),
		cycle,
	} {
		called := false
		got, err := program.Eval(t.Context(), map[string]any{
			"marker": func() any { called = true; return true },
			"value":  input,
		})
		if called || got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Errorf("Eval with %T = %v, %v, marker called %t; want preflight budget error", input, got, err, called)
		}
	}
}

func TestEvalNestedConcatRepresentation(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	program := check(t, runner, "[{'k': xs + xs}, xs]", celrun.Variable{Name: "xs", Type: "list<int>"}).Program
	input := []int64{1, 2}
	got, err := program.Eval(t.Context(), map[string]any{"xs": input})
	outer, ok := got.([]ref.Val)
	if err != nil || !ok || len(outer) != 2 {
		t.Fatalf("Eval = %T, %v; want two CEL values", got, err)
	}
	entries, ok := outer[0].Value().(map[ref.Val]ref.Val)
	if !ok {
		t.Fatalf("nested map = %T; want CEL map", outer[0].Value())
	}
	concat, ok := entries[types.String("k")].Value().([]ref.Val)
	if !ok || !slices.Equal(concat, []ref.Val{types.Int(1), types.Int(2), types.Int(1), types.Int(2)}) {
		t.Errorf("nested concat = %v; want four CEL ints", concat)
	}
	original, ok := outer[1].Value().([]int64)
	if !ok || &original[0] != &input[0] {
		t.Errorf("nested variable = %v; want original slice", original)
	}
}

func TestProtoConstructorRejectsLazyConcat(t *testing.T) {
	t.Parallel()
	runner := newRunner(t, celrun.WithCostLimit(100))
	plain := check(t, runner, "google.protobuf.ListValue{values: [1, 2]}").Program
	got, err := plain.Eval(t.Context(), nil)
	if list, ok := got.(*structpb.ListValue); err != nil || !ok || len(list.GetValues()) != 2 {
		t.Fatalf("Eval with plain list = %T, %v; want a protobuf list", got, err)
	}
	for _, expression := range []string{
		"google.protobuf.ListValue{values: xs + xs}",
		"google.protobuf.Struct{fields: {'k': [xs + xs]}}",
	} {
		program := check(t, runner, expression, celrun.Variable{Name: "xs", Type: "list<dyn>"}).Program
		got, err := program.Eval(t.Context(), map[string]any{"xs": make([]int64, 64)})
		if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Errorf("Eval(%s) = %T, %v; want a budget error before protobuf conversion", expression, got, err)
		}
	}
}
