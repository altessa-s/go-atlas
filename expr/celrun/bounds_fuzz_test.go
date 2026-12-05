// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
	"bytes"
	"errors"
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"github.com/altessa-s/go-atlas/expr/celrun"
)

func FuzzEvalBounds(f *testing.F) {
	f.Add(largeRegexSeed, uint8(64))
	f.Add("[", uint8(16))
	f.Add("a{1,64}", uint8(1))
	// Payloads from the concatenation and protobuf-constructor findings.
	// The pattern is still a regex; the count drives the fixed CEL programs.
	f.Add("{(xs + xs): 1}", uint8(4))
	f.Add("{dyn(xs + xs): 1}", uint8(4))
	f.Add("{'k': {(xs + xs): 1}}", uint8(4))
	f.Add("google.protobuf.ListValue{values: xs + xs}", uint8(50))
	f.Add("google.protobuf.ListValue{values: xs}", uint8(1))
	f.Add("s + s", uint8(60))
	f.Add("b + b", uint8(60))
	f.Add("s.contains(s)", uint8(200))
	f.Add("xs == xs", uint8(3))
	copies := strings.Repeat("xs,", 999) + "xs"
	f.Add("google.protobuf.ListValue{values: ["+copies+"]}", uint8(1))
	// Round-4 adversarial corpus seeds (zero-cost leaves, map in, []string, dyn ops, wrapped concat).
	f.Add(zeroCostDAGExpr(`""`, "==", 16), uint8(10))
	f.Add(`r.all(i, "a" in m)`, uint8(15))
	f.Add(nestedCopiesExpr("s1", "s2", 16), uint8(120))
	f.Add("r.map(i, dyn(s) + dyn(s))", uint8(100))
	f.Add("ys.all(y, [xs + xs] == [xs + xs])", uint8(40))
	f.Add("r.all(i, dyn(s) < dyn(t))", uint8(100))
	f.Add("r.all(i, dyn(s).startsWith(dyn(s)))", uint8(100))
	f.Add("r.all(i, size(dyn(s)) > 0)", uint8(100))

	runner := newRunner(f)
	limits := celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3}
	xs := celrun.Variable{Name: "xs", Type: "list<dyn>"}
	for _, expr := range []string{
		"google.protobuf.ListValue{values: xs + xs}",
		"google.protobuf.ListValue{values: xs}",
		"google.protobuf.ListValue{values: [" + copies + "]}",
		"google.protobuf.Struct{}",
		"google.protobuf.Value{}",
		"google.protobuf.Timestamp{seconds: 1}",
		"google.protobuf.Duration{seconds: 1}",
	} {
		checked, err := runner.Check([]celrun.Variable{xs}, expr, limits)
		if err != nil || checked.Program != nil || !hasIssue(checked.Issues, "protobuf message construction is not supported") {
			f.Fatalf("Check(%q) = program %t, %d issues, %v", expr, checked.Program != nil, len(checked.Issues), err)
		}
	}

	regex := check(f, runner, "'a'.matches(p)", celrun.Variable{Name: "p", Type: "string"}).Program
	const inputLimit = 32
	input := check(f, newRunner(f, celrun.WithInputLimit(inputLimit)), "true").Program
	concat := check(f, newRunner(f, celrun.WithCostLimit(100)), "[{'k': xs + xs}]",
		celrun.Variable{Name: "xs", Type: "list<int>"}).Program
	mapKey := check(f, newRunner(f, celrun.WithCostLimit(1000)), "{(xs + xs): 1}",
		celrun.Variable{Name: "xs", Type: "list<int>"}).Program
	const containsLimit = 100
	contains := check(f, newRunner(f, celrun.WithCostLimit(containsLimit)), "s.contains(s)",
		celrun.Variable{Name: "s", Type: "string"}).Program
	strEq := check(f, newRunner(f, celrun.WithCostLimit(100)), "xs == ys",
		celrun.Variable{Name: "xs", Type: "list<string>"}, celrun.Variable{Name: "ys", Type: "list<string>"}).Program
	mapIn := check(f, newRunner(f, celrun.WithCostLimit(200)), `r.all(i, "a" in m)`,
		celrun.Variable{Name: "m", Type: "map"}, celrun.Variable{Name: "r", Type: "list<int>"}).Program
	wrapEq := check(f, newRunner(f, celrun.WithCostLimit(100)), "r.all(i, [xs + xs] == [xs + xs])",
		celrun.Variable{Name: "xs", Type: "list<int>"}, celrun.Variable{Name: "r", Type: "list<int>"}).Program
	dynStr := check(f, newRunner(f, celrun.WithCostLimit(100)), `dyn(s) < dyn(t) && dyn(s).startsWith(dyn("a")) && size(dyn(s)) >= 0`,
		celrun.Variable{Name: "s", Type: "string"}, celrun.Variable{Name: "t", Type: "string"}).Program
	zeroLeaf := check(f, newRunner(f, celrun.WithCostLimit(100)), `r.all(i, ["", "", "", "", ""] == ["", "", "", "", ""])`,
		celrun.Variable{Name: "r", Type: "list<int>"}).Program

	largeNestedMap := map[string]any{"a": make([]any, 50_000)}

	f.Fuzz(func(t *testing.T, pattern string, count uint8) {
		if len(pattern) > 256 {
			pattern = pattern[:256]
		}
		got, err := regex.Eval(t.Context(), map[string]any{"p": pattern})
		parsed, parseErr := syntax.Parse(pattern, syntax.Perl)
		switch {
		case parseErr != nil:
			if err == nil || got != nil {
				t.Fatalf("invalid pattern evaluated as %v, %v", got, err)
			}
		case err == nil || pattern == largeRegexSeed:
			prog, compileErr := syntax.Compile(parsed.Simplify())
			if compileErr != nil {
				t.Fatal(compileErr)
			}
			if len(prog.Inst) > 4096 {
				if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
					t.Fatalf("oversized regex evaluated as %v, %v", got, err)
				}
				break
			}
			if want, _ := regexp.MatchString(pattern, "a"); got != want {
				t.Fatalf("regex evaluated as %v, want %v", got, want)
			}
		case got != nil || !errors.Is(err, celrun.ErrBudgetExceeded):
			t.Fatalf("valid regex evaluated as %v, %v; want a result or budget error", got, err)
		}

		xs := make([]int64, count)
		got, err = input.Eval(t.Context(), map[string]any{"xs": xs})
		if len(xs)+3 > inputLimit {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("oversized activation evaluated as %v, %v", got, err)
			}
		} else if got != true || err != nil {
			t.Fatalf("bounded activation evaluated as %v, %v", got, err)
		}

		got, err = concat.Eval(t.Context(), map[string]any{"xs": xs})
		if err != nil {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) || count <= 1 {
				t.Fatalf("concat evaluated as %T, %v", got, err)
			}
		} else if count > 50 {
			t.Fatal("oversized concat evaluated successfully")
		} else {
			list, ok := got.([]ref.Val)
			if !ok || len(list) != 1 {
				t.Fatalf("concat result = %T; want one CEL list element", got)
			}
			entries, ok := list[0].Value().(map[ref.Val]ref.Val)
			if !ok {
				t.Fatalf("concat entry = %T; want CEL map", list[0].Value())
			}
			if count > 0 {
				contents, ok := entries[types.String("k")].Value().([]ref.Val)
				if !ok || len(contents) != 2*int(count) {
					t.Fatalf("concat returned %T; want %d CEL elements", contents, 2*int(count))
				}
			}
		}

		got, err = mapKey.Eval(t.Context(), map[string]any{"xs": xs})
		if err != nil {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("map key evaluated as %T, %v", got, err)
			}
		} else if leakyConcat(got) {
			t.Fatal("map key leaked a lazy concatenation")
		}

		text := strings.Repeat("a", int(count))
		got, err = contains.Eval(t.Context(), map[string]any{"s": text})
		if int(count)*int(count) > containsLimit {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("contains evaluated as %v, %v", got, err)
			}
		} else if err != nil || got != true {
			t.Fatalf("contains(%d) = %v, %v; want true", count, got, err)
		}

		// []string equality must account for byte size, not element count.
		s1 := []string{text}
		s2 := []string{string(bytes.Repeat([]byte("a"), int(count)))}
		got, err = strEq.Eval(t.Context(), map[string]any{"xs": s1, "ys": s2})
		if 3+max(1, int(count)) > 100 {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("strEq(%d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
		} else if err != nil || got != true {
			t.Fatalf("strEq(%d) = %v, %v; want true", count, got, err)
		}

		// Map `in` must stay O(1) without scanning large nested map values.
		got, err = mapIn.Eval(t.Context(), map[string]any{"m": largeNestedMap, "r": make([]int64, int(count)%20)})
		if err != nil || got != true {
			t.Fatalf("mapIn(%d) = %v, %v; want true", count, got, err)
		}

		// Comprehension repeating wrapped concatenation must charge the shared budget.
		if count > 20 {
			got, err = wrapEq.Eval(t.Context(), map[string]any{"xs": make([]int64, count), "r": make([]int64, 5)})
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("wrapEq(%d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
		}

		// Dynamic string comparison, prefix, and size must charge byte size.
		got, err = dynStr.Eval(t.Context(), map[string]any{"s": text, "t": text + "b"})
		if count > 96 {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("dynStr(%d) = %v, %v; want ErrBudgetExceeded", count, got, err)
			}
		} else if count >= 1 && count <= 20 && (err != nil || got != true) {
			t.Fatalf("dynStr(%d) = %v, %v; want true", count, got, err)
		}

		// Nested empty strings cannot stack at zero cost.
		loopLen := int(count)%20 + 1
		got, err = zeroLeaf.Eval(t.Context(), map[string]any{"r": make([]int64, loopLen)})
		if loopLen >= 5 {
			if got != nil || !errors.Is(err, celrun.ErrBudgetExceeded) {
				t.Fatalf("zeroLeaf(%d) = %v, %v; want ErrBudgetExceeded", loopLen, got, err)
			}
		} else if loopLen <= 2 && (err != nil || got != true) {
			t.Fatalf("zeroLeaf(%d) = %v, %v; want true", loopLen, got, err)
		}
	})
}
