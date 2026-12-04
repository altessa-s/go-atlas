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
	"time"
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
	for _, expr := range []string{"[xs + xs]", "{'k': xs + xs}", "[{'k': [xs + xs]}]", "[xs + xs, xs + xs]", "{(xs + xs): 1}", "{dyn(xs + xs): 1}"} {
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
	limits := celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3}
	variable := celrun.Variable{Name: "xs", Type: "list<int>"}
	// One thousand references to a 50,000-element list. Check must reject this
	// before evaluation converts each reference into protobuf values.
	copies := strings.Repeat("xs,", 999) + "xs"
	expressions := []string{
		"google.protobuf.ListValue{values: [" + copies + "]}",
		"google.protobuf.ListValue{values: xs}",
		"google.protobuf.ListValue{values: [1, 2]}",
		"google.protobuf.ListValue{values: xs + xs}",
		"google.protobuf.Struct{fields: {'k': [xs]}}",
		"google.protobuf.Value{}",
		"google.protobuf.Any{}",
		"google.protobuf.Timestamp{seconds: 1}",
		"google.protobuf.Duration{seconds: 1}",
		"google.protobuf.Int64Value{value: 1}",
		"google.protobuf.StringValue{value: 'a'}",
		"google.protobuf.BoolValue{value: true}",
		"google.protobuf.BytesValue{value: b'a'}",
		"google.protobuf.DoubleValue{value: 1.0}",
		"google.protobuf.FloatValue{value: 1.0}",
		"google.protobuf.UInt64Value{value: 1u}",
		"google.protobuf.ListValue{values: [google.protobuf.Value{}]}",
	}
	for _, runner := range []*celrun.Runner{newRunner(t), newRunner(t, celrun.WithCostLimit(100))} {
		for _, expression := range expressions {
			checked, err := runner.Check([]celrun.Variable{variable}, expression, limits)
			if err != nil || checked.Program != nil || !hasIssue(checked.Issues, "protobuf message construction is not supported") {
				t.Errorf("Check(%q) = program %t, %d issues, %v; want a protobuf construction issue",
					expression, checked.Program != nil, len(checked.Issues), err)
			}
		}
	}
	for _, expr := range []string{`timestamp("1970-01-01T00:00:00Z")`, `duration("1s")`} {
		checked, err := newRunner(t).Check(nil, expr, limits)
		if err != nil || checked.Program == nil || len(checked.Issues) != 0 {
			t.Fatalf("Check(%s) = %+v, %v; want a program", expr, checked, err)
		}
	}
}

func hasIssue(issues []celrun.Issue, text string) bool {
	for _, issue := range issues {
		if strings.Contains(issue.Message, text) {
			return true
		}
	}
	return false
}

func TestLazyMapKeyMaterialized(t *testing.T) {
	t.Parallel()
	runner := newRunner(t, celrun.WithCostLimit(1000))
	values := map[string]any{"xs": []int64{1, 2, 3, 4}}
	variable := celrun.Variable{Name: "xs", Type: "list<int>"}
	for _, expr := range []string{"{(xs + xs): 1}", "{dyn(xs + xs): 1}", "{'k': {(xs + xs): 1}}", "xs.map(x, xs + xs)"} {
		got, err := check(t, runner, expr, variable).Program.Eval(t.Context(), values)
		if err != nil {
			t.Errorf("Eval(%s) = %v", expr, err)
			continue
		}
		if leakyConcat(got) {
			t.Errorf("Eval(%s) leaked a lazy concatenation", expr)
		}
	}
}

func leakyConcat(v any) bool {
	if strings.Contains(fmt.Sprintf("%T", v), "concatList") {
		return true
	}
	switch val := v.(type) {
	case []ref.Val:
		for _, element := range val {
			if leakyConcat(element) {
				return true
			}
		}
	case map[ref.Val]ref.Val:
		for key, element := range val {
			if leakyConcat(key) || leakyConcat(element) {
				return true
			}
		}
	case ref.Val:
		return leakyConcat(val.Value())
	}
	return false
}

func TestConcatTreeBudget(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	variable := celrun.Variable{Name: "xs", Type: "list<int>"}
	values := map[string]any{"xs": make([]int64, 60_000)}
	tree := balancedConcat(1024)
	half := balancedConcat(512)
	for _, expr := range []string{
		"1 in " + tree,
		half + " == " + half,
		half + " != " + half,
		"(" + tree + ").size()",
		"(" + half + ").map(x, x)",
		"(" + half + ").filter(x, x == 0)",
		"(" + half + ").all(x, x == 0)",
		"(" + half + ").exists(x, x == 1)",
	} {
		t.Run(expr[:min(24, len(expr))], func(t *testing.T) {
			program := check(t, runner, expr, variable).Program
			err := evalWithin(t, program, values)
			if !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("Eval = %v; want budget error", err)
			}
		})
	}
}

func TestConcatSizeBound(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	variable := celrun.Variable{Name: "xs", Type: "list<int>"}
	values := map[string]any{"xs": make([]int64, 60_000)}
	program := check(t, runner, "("+balancedConcat(2)+").size()", variable).Program
	if err := evalWithin(t, program, values); !errors.Is(err, celrun.ErrBudgetExceeded) {
		t.Fatalf("Eval = %v; want budget error", err)
	}
}

func TestNestedListEqualityBudget(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	variable := celrun.Variable{Name: "xs", Type: "list<int>"}
	values := map[string]any{"xs": make([]int64, 1_000)}
	side := "[" + strings.Repeat("xs,", 199) + "xs]"
	program := check(t, runner, side+" == "+side, variable).Program
	if err := evalWithin(t, program, values); !errors.Is(err, celrun.ErrBudgetExceeded) {
		t.Fatalf("Eval = %v; want budget error", err)
	}
	small := check(t, runner, "xs == xs", variable).Program
	got, err := small.Eval(t.Context(), map[string]any{"xs": []int64{1, 2, 3}})
	if err != nil || got != true {
		t.Fatalf("Eval(xs == xs) = %v, %v; want true", got, err)
	}
}

func TestStringConcatBudget(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	long := strings.Repeat("a", 60_000)
	for _, expr := range []string{"s + s", "b + b", "s.contains(s)"} {
		t.Run(expr, func(t *testing.T) {
			var values map[string]any
			var variable celrun.Variable
			switch expr {
			case "b + b":
				variable = celrun.Variable{Name: "b", Type: "dyn"}
				values = map[string]any{"b": []byte(long)}
			case "s.contains(s)":
				// The product of the lengths exceeds the default cost limit and the
				// old scan still finishes quickly, so the assertion is the error.
				text := strings.Repeat("a", 400)
				variable = celrun.Variable{Name: "s", Type: "string"}
				values = map[string]any{"s": text}
			default:
				variable = celrun.Variable{Name: "s", Type: "string"}
				values = map[string]any{"s": long}
			}
			program := check(t, runner, expr, variable).Program
			if err := evalWithin(t, program, values); !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("Eval(%s) = %v; want budget error", expr, err)
			}
		})
	}
	got, err := check(t, runner, `"a" + "b"`).Program.Eval(t.Context(), nil)
	if err != nil || got != "ab" {
		t.Fatalf("Eval short concat = %v, %v; want ab", got, err)
	}
	got, err = check(t, runner, `b"a" + b"b"`).Program.Eval(t.Context(), nil)
	if err != nil || string(got.([]byte)) != "ab" {
		t.Fatalf("Eval short bytes concat = %v, %v; want ab", got, err)
	}
}

func evalWithin(t *testing.T, program *celrun.Program, values map[string]any) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := program.Eval(context.Background(), values)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("evaluation did not return within 5s")
	}
	return nil
}

func balancedConcat(leaves int) string {
	parts := make([]string, leaves)
	for i := range parts {
		parts[i] = "xs"
	}
	for len(parts) > 1 {
		next := make([]string, 0, (len(parts)+1)/2)
		for i := 0; i < len(parts); i += 2 {
			if i+1 == len(parts) {
				next = append(next, parts[i])
				break
			}
			next = append(next, "("+parts[i]+"+"+parts[i+1]+")")
		}
		parts = next
	}
	return parts[0]
}
