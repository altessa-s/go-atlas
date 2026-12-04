// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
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
	})
}
