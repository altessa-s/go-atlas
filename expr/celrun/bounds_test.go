// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
	"bytes"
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
	cycle := make(map[string]any)
	cycle["self"] = cycle
	for _, input := range []any{
		[]any{"abcdefgh", "ijklmnop", "qrstuvwx"},
		map[string]bool{strings.Repeat("a", 32): true},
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

func evalValWithin(t *testing.T, program *celrun.Program, values map[string]any, timeout time.Duration) (any, error) {
	t.Helper()
	type evalRes struct {
		val any
		err error
	}
	done := make(chan evalRes, 1)
	go func() {
		v, err := program.Eval(context.Background(), values)
		done <- evalRes{val: v, err: err}
	}()
	select {
	case res := <-done:
		return res.val, res.err
	case <-time.After(timeout):
		t.Fatalf("evaluation did not return within %v", timeout)
		return nil, nil
	}
}

func repeatExpr(item string, count int) string {
	if count <= 0 {
		return ""
	}
	return strings.Repeat(item+",", count-1) + item
}

func zeroCostDAGExpr(leaf, op string, k int) string {
	aList := "[" + repeatExpr("a", k) + "]"
	bList := "[" + repeatExpr("b", k) + "]"
	cList := "[" + repeatExpr("c", k) + "]"
	var inner string
	switch op {
	case "==", "!=":
		inner = cList + " " + op + " " + cList
	case "in":
		inner = "dyn(" + leaf + ") in " + cList
	default:
		panic("unsupported op: " + op)
	}
	return "[" + leaf + "].map(a, [" + aList + "].map(b, [" + bList + "].map(c, " + inner + ")))"
}

func nestedCopiesExpr(leftVar, rightVar string, k int) string {
	lInner := "[" + repeatExpr(leftVar, k) + "]"
	rInner := "[" + repeatExpr(rightVar, k) + "]"
	aList := "[" + repeatExpr("a", k) + "]"
	bList := "[" + repeatExpr("b", k) + "]"
	return "[" + lInner + "].map(a, [" + rInner + "].map(b, " + aList + " == " + bList + "))"
}

func TestAggregateCostMatrix(t *testing.T) {
	t.Parallel()
	// A generous wall-clock bound: the cases it guards take minutes or gigabytes when the
	// accounting is missing, and a 2 second bound flakes under -race on a loaded runner.
	const bound = 20 * time.Second
	defaultRunner := newRunner(t)
	tightRunner := newRunner(t, celrun.WithCostLimit(100))

	type matrixCase struct {
		name    string
		runner  *celrun.Runner
		vars    []celrun.Variable
		expr    string
		values  map[string]any
		wantErr bool
		wantVal any
		checkFn func(t *testing.T, got any, err error)
	}

	// Build large map with 12,000 3-byte keys -> int64(0).
	largeMap := make(map[string]any, 12_000)
	for i := range 12_000 {
		key := string([]byte{
			byte('a' + i%26),
			byte('a' + (i/26)%26),
			byte('a' + (i/676)%26),
		})
		largeMap[key] = int64(0)
	}
	// Build 50 distinct 1,200-byte strings in []string.
	distinctStrings := make([]string, 50)
	for i := range distinctStrings {
		distinctStrings[i] = fmt.Sprintf("%04d%s", i, strings.Repeat("a", 1196))
	}
	distinctNeedle := "9999" + strings.Repeat("a", 1196)

	// Distinct backing buffers so Go string equality cannot pointer-short-circuit.
	strA1 := strings.Repeat("a", 32_000)
	strA2 := string(bytes.Repeat([]byte("a"), 32_000))
	bytesA1 := bytes.Repeat([]byte("a"), 32_000)
	bytesA2 := bytes.Repeat([]byte("a"), 32_000)

	str25kA := strings.Repeat("a", 25_000)
	str25kB := strings.Repeat("a", 24_999) + "b"
	bytes25kA := bytes.Repeat([]byte("a"), 25_000)
	bytes25kB := append(bytes.Repeat([]byte("a"), 24_999), 'b')

	str50k := strings.Repeat("a", 50_000)
	bytes50k := bytes.Repeat([]byte("a"), 50_000)

	xs40k := make([]int64, 40_000)
	xs50k := make([]int64, 50_000)
	xs60k := make([]int64, 60_000)
	xs500 := make([]int64, 500)
	ys10k := make([]int64, 10_000)

	// Build large constant list (2,000 elements) and map (200 entries).
	constList2k := "[" + repeatExpr("1", 2000) + "]"
	mapEntries := make([]string, 200)
	for i := range mapEntries {
		mapEntries[i] = fmt.Sprintf("'k%d':1", i)
	}
	constMap200 := "{" + strings.Join(mapEntries, ",") + "}"

	cases := []matrixCase{
		// 1. Agy R3 Blocker 1: zero-cost leaves DAG (zero variables, nil activation, k=500).
		{
			name:    "zero_leaf_empty_str_eq",
			runner:  defaultRunner,
			expr:    zeroCostDAGExpr(`""`, "==", 500),
			wantErr: true,
		},
		{
			name:    "zero_leaf_empty_str_ne",
			runner:  defaultRunner,
			expr:    zeroCostDAGExpr(`""`, "!=", 500),
			wantErr: true,
		},
		{
			name:    "zero_leaf_empty_str_in",
			runner:  defaultRunner,
			expr:    zeroCostDAGExpr(`""`, "in", 500),
			wantErr: true,
		},
		{
			name:    "zero_leaf_empty_bytes_eq",
			runner:  defaultRunner,
			expr:    zeroCostDAGExpr(`b""`, "==", 500),
			wantErr: true,
		},
		{
			name:    "zero_leaf_empty_list_eq",
			runner:  defaultRunner,
			expr:    zeroCostDAGExpr(`[]`, "==", 500),
			wantErr: true,
		},
		{
			name:    "zero_leaf_empty_map_eq",
			runner:  defaultRunner,
			expr:    zeroCostDAGExpr(`{}`, "==", 500),
			wantErr: true,
		},

		// 2. Agy R3 Blocker 2: in on traits.Mapper / map[string]any must stay O(1).
		{
			name:    "map_in_large_values_literal_ok",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}},
			expr:    `"a" in {"a": xs, "b": xs, "c": xs}`,
			values:  map[string]any{"xs": xs40k},
			wantVal: true,
		},
		{
			name:    "map_in_large_nested_value_loop_ok",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, "a" in m)`,
			values:  map[string]any{"m": map[string]any{"a": make([]any, 50_000)}, "r": make([]int64, 15_000)},
			wantVal: true,
		},
		{
			name:    "map_in_12k_keys_single_ok",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}},
			expr:    `"aaa" in m`,
			values:  map[string]any{"m": largeMap},
			wantVal: true,
		},
		{
			name:    "map_in_12k_keys_10k_loop_ok",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, "aaa" in m)`,
			values:  map[string]any{"m": largeMap, "r": make([]int64, 10_000)},
			wantVal: true,
		},
		{
			name:    "map_in_12k_keys_16k_loop_bounded",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, "aaa" in m)`,
			values:  map[string]any{"m": largeMap, "r": make([]int64, 16_000)},
			wantErr: true,
		},
		{
			name:    "map_in_large_needle_loop_bounded",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}, {Name: "k", Type: "string"}},
			expr:    `r.all(i, !(k in m))`,
			values:  map[string]any{"m": map[string]any{"a": int64(1)}, "r": make([]int64, 1_000), "k": str50k},
			wantErr: true,
		},

		// 3. Agy R3 Blocker 3: byte size of native []string and maps.
		{
			name:    "native_string_slice_nested_eq",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s1", Type: "list<string>"}, {Name: "s2", Type: "list<string>"}},
			expr:    nestedCopiesExpr("s1", "s2", 300),
			values:  map[string]any{"s1": []string{strA1}, "s2": []string{strA2}},
			wantErr: true,
		},
		{
			name:    "native_map_string_string_nested_eq",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m1", Type: "dyn"}, {Name: "m2", Type: "dyn"}},
			expr:    nestedCopiesExpr("m1", "m2", 300),
			values:  map[string]any{"m1": map[string]string{"k": strA1}, "m2": map[string]string{"k": strA2}},
			wantErr: true,
		},
		{
			name:    "native_map_string_bytes_nested_eq",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m1", Type: "dyn"}, {Name: "m2", Type: "dyn"}},
			expr:    nestedCopiesExpr("m1", "m2", 300),
			values:  map[string]any{"m1": map[string][]byte{"k": bytesA1}, "m2": map[string][]byte{"k": bytesA2}},
			wantErr: true,
		},
		{
			name:    "native_map_int_string_nested_eq",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m1", Type: "dyn"}, {Name: "m2", Type: "dyn"}},
			expr:    nestedCopiesExpr("m1", "m2", 300),
			values:  map[string]any{"m1": map[int64]string{1: strA1}, "m2": map[int64]string{1: strA2}},
			wantErr: true,
		},
		{
			name:    "native_string_slice_nested_eq_200",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s1", Type: "list<string>"}, {Name: "s2", Type: "list<string>"}},
			expr:    nestedCopiesExpr("s1", "s2", 200),
			values:  map[string]any{"s1": []string{strA1}, "s2": []string{strA2}},
			wantErr: true,
		},
		{
			name:    "native_map_string_string_nested_eq_200",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m1", Type: "dyn"}, {Name: "m2", Type: "dyn"}},
			expr:    nestedCopiesExpr("m1", "m2", 200),
			values:  map[string]any{"m1": map[string]string{"k": strA1}, "m2": map[string]string{"k": strA2}},
			wantErr: true,
		},
		{
			name:    "native_string_slice_in_tight_limit",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<string>"}, {Name: "needle", Type: "string"}},
			expr:    `needle in xs`,
			values:  map[string]any{"xs": distinctStrings, "needle": distinctNeedle},
			wantErr: true,
		},
		{
			name:    "native_string_slice_short_needle_in_tight_limit",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<string>"}},
			expr:    `"a" in xs`,
			values:  map[string]any{"xs": distinctStrings},
			wantErr: true,
		},

		// 4. Agy R3 Should-Fix 4: shared budget & dyn polymorphic calls.
		{
			name:    "dyn_add_string_map",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.map(i, s + s)`,
			values:  map[string]any{"s": str50k, "r": make([]int64, 6_000)},
			wantErr: true,
		},
		{
			name:    "dyn_add_bytes_map",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.map(i, s + s)`,
			values:  map[string]any{"s": bytes50k, "r": make([]int64, 6_000)},
			wantErr: true,
		},
		{
			name:    "dyn_add_string_all_ne",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, (s + s) != "")`,
			values:  map[string]any{"s": str50k, "r": make([]int64, 14_000)},
			wantErr: true,
		},
		{
			name:    "dyn_in_list_all",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, !(1 in dyn(xs)))`,
			values:  map[string]any{"xs": xs50k, "r": make([]int64, 15_000)},
			wantErr: true,
		},
		{
			name:    "dyn_in_list_short_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, !(1 in dyn(xs)))`,
			values:  map[string]any{"xs": xs50k, "r": xs500},
			wantErr: true,
		},
		{
			name:    "nested_map_eq_all",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "m", Type: "map"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, m == m)`,
			values:  map[string]any{"m": map[string]any{"x": xs50k}, "r": make([]int64, 15_000)},
			wantErr: true,
		},
		{
			name:    "nested_list_eq_all",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "a", Type: "list<int>"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, [a, a] == [a, a])`,
			values:  map[string]any{"a": xs50k, "r": make([]int64, 3_000)},
			wantErr: true,
		},
		{
			name:    "dyn_string_lt_all",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "dyn"}, {Name: "t", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, s < t)`,
			values:  map[string]any{"s": str25kA, "t": str25kB, "r": make([]int64, 15_000)},
			wantErr: true,
		},
		{
			name:    "dyn_string_le_all",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "dyn"}, {Name: "t", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, s <= t)`,
			values:  map[string]any{"s": str25kA, "t": str25kB, "r": make([]int64, 15_000)},
			wantErr: true,
		},
		{
			name:    "dyn_string_gt_all",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "dyn"}, {Name: "t", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, t > s)`,
			values:  map[string]any{"s": str25kA, "t": str25kB, "r": make([]int64, 15_000)},
			wantErr: true,
		},
		{
			name:    "dyn_string_ge_all",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "dyn"}, {Name: "t", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, t >= s)`,
			values:  map[string]any{"s": str25kA, "t": str25kB, "r": make([]int64, 15_000)},
			wantErr: true,
		},
		{
			name:    "dyn_bytes_lt_all",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "dyn"}, {Name: "t", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, s < t)`,
			values:  map[string]any{"s": bytes25kA, "t": bytes25kB, "r": make([]int64, 15_000)},
			wantErr: true,
		},

		// 5. Grok R3 Should-Fix: 1-element wrapper around max-size concat + comprehension repetition.
		{
			name:    "wrapped_concat_list_eq_50k",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "ys", Type: "list<int>"}},
			expr:    `ys.all(y, [xs + xs] == [xs + xs])`,
			values:  map[string]any{"xs": xs50k, "ys": ys10k},
			wantErr: true,
		},
		{
			name:    "wrapped_concat_list_eq_40k",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "ys", Type: "list<int>"}},
			expr:    `ys.all(y, [xs + xs] == [xs + xs])`,
			values:  map[string]any{"xs": xs40k, "ys": ys10k},
			wantErr: true,
		},
		{
			name:    "wrapped_concat_map_eq_50k",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "ys", Type: "list<int>"}},
			expr:    `ys.all(y, {'k': xs + xs} == {'k': xs + xs})`,
			values:  map[string]any{"xs": xs50k, "ys": ys10k},
			wantErr: true,
		},
		{
			name:    "wrapped_concat_map_eq_40k",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "ys", Type: "list<int>"}},
			expr:    `ys.all(y, {'k': xs + xs} == {'k': xs + xs})`,
			values:  map[string]any{"xs": xs40k, "ys": ys10k},
			wantErr: true,
		},
		{
			name:    "wrapped_concat_in_50k",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "ys", Type: "list<int>"}},
			expr:    `ys.all(y, !(dyn(1) in [xs + xs]))`,
			values:  map[string]any{"xs": xs50k, "ys": ys10k},
			wantErr: true,
		},
		{
			name:    "wrapped_concat_in_40k",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "ys", Type: "list<int>"}},
			expr:    `ys.all(y, !(dyn(1) in [xs + xs]))`,
			values:  map[string]any{"xs": xs40k, "ys": ys10k},
			wantErr: true,
		},
		{
			name:    "wrapped_concat_in_40k_short_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "ys", Type: "list<int>"}},
			expr:    `ys.all(y, !(dyn(1) in [xs + xs]))`,
			values:  map[string]any{"xs": xs40k, "ys": xs500},
			wantErr: true,
		},
		{
			name:    "wrapped_concat_exists_40k",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "ys", Type: "list<int>"}},
			expr:    `ys.exists(y, [xs + xs] != [xs + xs])`,
			values:  map[string]any{"xs": xs40k, "ys": ys10k},
			wantErr: true,
		},
		{
			name:    "wrapped_concat_filter_40k",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "ys", Type: "list<int>"}},
			expr:    `ys.filter(y, [xs + xs] == [xs + xs])`,
			values:  map[string]any{"xs": xs40k, "ys": ys10k},
			wantErr: true,
		},
		{
			name:    "wrapped_concat_map_40k",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}, {Name: "ys", Type: "list<int>"}},
			expr:    `ys.map(y, [xs + xs] == [xs + xs])`,
			values:  map[string]any{"xs": xs40k, "ys": ys10k},
			wantErr: true,
		},

		// 6. Grok R3 Nit: scalar native list equality under tight cost limit.
		{
			name:    "scalar_slice_50k_eq_tight",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}},
			expr:    `xs == xs`,
			values:  map[string]any{"xs": xs50k},
			wantErr: true,
		},
		{
			name:    "scalar_slice_500_eq_tight",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}},
			expr:    `xs == xs`,
			values:  map[string]any{"xs": xs500},
			wantErr: true,
		},

		// 7. Class-level sibling bypasses.
		{
			name:    "string_size_method_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, s.size() > 0)`,
			values:  map[string]any{"s": str50k, "r": make([]int64, 15_000)},
			wantErr: true,
		},
		{
			name:    "dyn_string_size_func_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, size(dyn(s)) > 0)`,
			values:  map[string]any{"s": str50k, "r": xs500},
			wantErr: true,
		},
		{
			name:    "dyn_startsWith_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, dyn(s).startsWith(dyn(s)))`,
			values:  map[string]any{"s": str50k, "r": xs500},
			wantErr: true,
		},
		{
			name:    "dyn_endsWith_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, dyn(s).endsWith(dyn(s)))`,
			values:  map[string]any{"s": str50k, "r": xs500},
			wantErr: true,
		},
		{
			name:    "dyn_contains_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, !(dyn(s).contains(dyn("b"))))`,
			values:  map[string]any{"s": str50k, "r": xs500},
			wantErr: true,
		},
		{
			name:    "dyn_bytes_conversion_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.map(i, bytes(dyn(s)))`,
			values:  map[string]any{"s": str50k, "r": make([]int64, 6_000)},
			wantErr: true,
		},
		{
			name:    "dyn_string_conversion_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "b", Type: "dyn"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.map(i, string(b))`,
			values:  map[string]any{"b": bytes50k, "r": make([]int64, 6_000)},
			wantErr: true,
		},
		{
			name:    "dyn_matches_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}, {Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, !(dyn(s).matches(dyn("b"))))`,
			values:  map[string]any{"s": str50k, "r": xs500},
			wantErr: true,
		},
		{
			name:    "large_list_literal_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, ` + constList2k + `.size() > 0)`,
			values:  map[string]any{"r": make([]int64, 5_000)},
			wantErr: true,
		},
		{
			name:    "large_map_literal_loop",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "r", Type: "list<int>"}},
			expr:    `r.all(i, ` + constMap200 + `.size() > 0)`,
			values:  map[string]any{"r": make([]int64, 2_000)},
			wantErr: true,
		},
		{
			name:    "error_absorption_or_true_eq",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}},
			expr:    `((xs + xs) == (xs + xs)) || true`,
			values:  map[string]any{"xs": xs60k},
			wantErr: true,
		},
		{
			name:    "error_absorption_or_true_matches",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "p", Type: "string"}},
			expr:    `"".matches(p) || true`,
			values:  map[string]any{"p": largeRegexSeed},
			wantErr: true,
		},

		// 8. Legitimate controls.
		{
			name:   "legit_40k_concat_under_100k",
			runner: defaultRunner,
			vars:   []celrun.Variable{{Name: "xs", Type: "list<int>"}},
			expr:   `xs + xs`,
			values: map[string]any{"xs": xs40k},
			checkFn: func(t *testing.T, got any, err error) {
				t.Helper()
				list, ok := got.([]ref.Val)
				if err != nil || !ok || len(list) != 80_000 {
					t.Fatalf("got %T (len=%d), %v; want []ref.Val len 80000", got, len(list), err)
				}
			},
		},
		{
			name:    "legit_40k_concat_size",
			runner:  defaultRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}},
			expr:    `(xs + xs).size()`,
			values:  map[string]any{"xs": xs40k},
			wantVal: int64(80_000),
		},
		{
			name:    "legit_length_mismatch_ne_tight",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "xs", Type: "list<int>"}},
			expr:    `xs != []`,
			values:  map[string]any{"xs": xs50k},
			wantVal: true,
		},
		{
			name:    "legit_short_prefix_startsWith_tight",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}},
			expr:    `s.startsWith("a")`,
			values:  map[string]any{"s": str50k},
			wantVal: true,
		},
		{
			name:    "legit_short_suffix_endsWith_tight",
			runner:  tightRunner,
			vars:    []celrun.Variable{{Name: "s", Type: "string"}},
			expr:    `s.endsWith("a")`,
			values:  map[string]any{"s": str50k},
			wantVal: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			program := check(t, tc.runner, tc.expr, tc.vars...).Program
			got, err := evalValWithin(t, program, tc.values, bound)
			if tc.checkFn != nil {
				tc.checkFn(t, got, err)
				return
			}
			if tc.wantErr {
				if !errors.Is(err, celrun.ErrBudgetExceeded) {
					t.Fatalf("Eval = %T, %v; want ErrBudgetExceeded", got, err)
				}
				return
			}
			if err != nil || got != tc.wantVal {
				t.Fatalf("Eval = %T, %v; want %v", got, err, tc.wantVal)
			}
		})
	}

	t.Run("no_scan_before_reject", func(t *testing.T) {
		t.Parallel()
		list := &cancelOnGetList{
			Lister: types.NewList(types.DefaultTypeAdapter, make([]int64, 50_000)),
			cancel: func() {},
		}
		program := check(t, tightRunner, `xs == xs`, celrun.Variable{Name: "xs", Type: "dyn"}).Program
		got, err := evalValWithin(t, program, map[string]any{"xs": list}, bound)
		if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
			t.Fatalf("Eval = %v, %v; want ErrBudgetExceeded", got, err)
		}
		if list.reads != 0 {
			t.Fatalf("list.reads = %d, want 0 (must reject before scanning)", list.reads)
		}
	})
}
