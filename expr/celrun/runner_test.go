// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/altessa-s/go-atlas/expr/celrun"
)

func newRunner(t testing.TB, opts ...celrun.Option) *celrun.Runner {
	t.Helper()
	runner, err := celrun.New(opts...)
	if err != nil {
		t.Fatalf("celrun.New: %v", err)
	}
	return runner
}

func check(t testing.TB, runner *celrun.Runner, expression string, variables ...celrun.Variable) celrun.Checked {
	t.Helper()
	checked, err := runner.Check(variables, expression, celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3})
	if err != nil || checked.Program == nil || len(checked.Issues) != 0 {
		t.Fatalf("Check(%q) = %+v, %v", expression, checked, err)
	}
	return checked
}

func TestDeclaredTypes(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	for _, test := range []struct {
		spelling string
		value    any
	}{
		{"string", "Hello"}, {"int", int64(3)}, {"double", 3.5}, {"bool", true},
		{"timestamp", time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}, {"duration", 2 * time.Second},
		{"list<string>", []string{"x"}}, {"list<int>", []int64{1}}, {"list<double>", []float64{1.2}},
		{"list<dyn>", []any{"x", true}}, {"map", map[string]any{"key": int64(1)}}, {"dyn", "dynamic"},
	} {
		t.Run(test.spelling, func(t *testing.T) {
			t.Parallel()
			checked := check(t, runner, "value", celrun.Variable{Name: "value", Type: test.spelling})
			if checked.ResultType != test.spelling {
				t.Errorf("ResultType = %q, want %q", checked.ResultType, test.spelling)
			}
			got, err := checked.Program.Eval(t.Context(), map[string]any{"value": test.value})
			if err != nil || !reflect.DeepEqual(got, test.value) {
				t.Errorf("Eval = %#v (%T), %v; want %#v (%T)", got, got, err, test.value, test.value)
			}
		})
	}
}

func TestResultTypes(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	for _, test := range []struct {
		expr, display, full string
		kind                celrun.ResultKind
	}{
		{`1 < 2.5`, "bool", "bool", celrun.ResultKindBool},
		{`value`, "dyn", "dyn", celrun.ResultKindDyn},
		{`1u`, "dyn", "uint", celrun.ResultKindOther},
		{`b"x"`, "dyn", "bytes", celrun.ResultKindOther},
		{`null`, "dyn", "null_type", celrun.ResultKindOther},
		{`[true]`, "dyn", "list(bool)", celrun.ResultKindOther},
		{`{'x': 1}`, "map", "map(string, int)", celrun.ResultKindOther},
		{`{1: 'x'}`, "dyn", "map(int, string)", celrun.ResultKindOther},
	} {
		t.Run(test.expr, func(t *testing.T) {
			t.Parallel()
			got := check(t, runner, test.expr, celrun.Variable{Name: "value", Type: "dyn"})
			if got.ResultType != test.display || got.CELType != test.full || got.ResultKind != test.kind {
				t.Errorf("types for %s = (%s, %s, %v), want (%s, %s, %v)",
					test.expr, got.ResultType, got.CELType, got.ResultKind, test.display, test.full, test.kind)
			}
		})
	}
}

func TestStandardEnvironment(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	expr := `1 < 2.5 && ['go', 'cel'].exists(s, s == 'cel') && !'Go'.contains('go') && event.getHours() == 21`
	checked := check(t, runner, expr, celrun.Variable{Name: "event", Type: "timestamp"})
	event := time.Date(2026, 12, 2, 0, 0, 0, 0, time.FixedZone("UTC+3", 3*60*60))
	if got, err := checked.Program.Eval(t.Context(), map[string]any{"event": event}); err != nil || got != true {
		t.Errorf("Eval = %v, %v; want true", got, err)
	}
}

func TestIssueSpans(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	for _, test := range []struct {
		name, expr string
		want       celrun.Span
	}{
		{"syntax after Cyrillic", `'Ж' )`, celrun.Span{Start: 4, End: 5, Line: 1, Column: 5}},
		{"syntax after astral", `true &&` + "\n" + `'😀' )`, celrun.Span{Start: 13, End: 14, Line: 2, Column: 6}},
		{"undeclared after astral", `true &&` + "\n" + `'Ж😀' == missing`, celrun.Span{Start: 17, End: 24, Line: 2, Column: 10}},
		{"unexpected astral", `true 😀`, celrun.Span{Start: 5, End: 7, Line: 1, Column: 6}},
		{"end of input", `'😀' ==`, celrun.Span{Start: 7, End: 7, Line: 1, Column: 8}},
		{"end of empty line", "true &&\n", celrun.Span{Start: 8, End: 8, Line: 2, Column: 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			checked, err := runner.Check(nil, test.expr, celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3})
			if err != nil || checked.Program != nil || len(checked.Issues) != 1 {
				t.Fatalf("Check(%q) = %+v, %v; want one issue", test.expr, checked, err)
			}
			if got := checked.Issues[0]; got.Span != test.want || got.Message == "" {
				t.Errorf("issue = %+v, want span %+v", got, test.want)
			}
		})
	}
}

func TestStringLiterals(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	expr := `['Ж😀', r"Go\n"].exists(s, s == "\u0041") && b'bytes' == b'bytes'`
	want := []celrun.Literal{
		{Value: "Ж😀", Span: celrun.Span{Start: 1, End: 6, Line: 1, Column: 2}},
		{Value: `Go\n`, Span: celrun.Span{Start: 8, End: 15, Line: 1, Column: 9}},
		{Value: "A", Span: celrun.Span{Start: 32, End: 40, Line: 1, Column: 33}},
	}
	if got := check(t, runner, expr).Literals; !slices.Equal(got, want) {
		t.Errorf("Literals = %+v, want %+v", got, want)
	}
	checked, err := runner.Check(nil, `'😀' == missing`, celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3})
	if err != nil || len(checked.Issues) != 1 || len(checked.Literals) != 1 || checked.Literals[0].Value != "😀" {
		t.Errorf("Check with type error = %+v, %v; want the issue and string literal", checked, err)
	}
}

func TestCheckLimitsAndValidators(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	for _, test := range []struct {
		name, expr string
		valid      bool
	}{
		{"8192 code points", `"` + strings.Repeat("😀", 8190) + `"`, true},
		{"8193 code points", `"` + strings.Repeat("😀", 8191) + `"`, false},
		{"depth 64", strings.Repeat("0 + ", 64) + "0", true},
		{"depth 65", strings.Repeat("0 + ", 65) + "0", false},
		{"nesting 3", `[1].all(a, [1].all(b, [1].all(c, a == c)))`, true},
		{"nesting 4", `[1].all(a, [1].all(b, [1].all(c, [1].all(d, a == d))))`, false},
		{"malformed regex", `"text".matches("[")`, false},
		{"malformed duration", `duration("tomorrow")`, false},
		{"malformed timestamp", `timestamp("tomorrow")`, false},
		{"extension unavailable", `"text".lowerAscii()`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			checked, err := runner.Check(nil, test.expr, celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3})
			if err != nil || (checked.Program != nil) != test.valid || (len(checked.Issues) == 0) != test.valid {
				t.Errorf("Check = program %t, issues %v, error %v; want valid %t", checked.Program != nil, checked.Issues, err, test.valid)
			}
		})
	}
}

func TestRegexLiteralValidation(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	limits := celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3}
	for _, test := range []struct {
		expression string
		want       celrun.Span
	}{
		{`matches('Ж😀', '😀[')`, celrun.Span{Start: 15, End: 20, Line: 1, Column: 16}},
		{`'Ж😀'.matches('😀[')`, celrun.Span{Start: 14, End: 19, Line: 1, Column: 15}},
	} {
		checked, err := runner.Check(nil, test.expression, limits)
		if err != nil || checked.Program != nil || len(checked.Issues) != 1 {
			t.Errorf("Check(%q) = %+v, %v; want one issue", test.expression, checked, err)
			continue
		}
		if issue := checked.Issues[0]; issue.Span != test.want || issue.Message != "invalid matches argument" {
			t.Errorf("Check(%q) issue = %+v, want invalid matches argument at %+v", test.expression, issue, test.want)
		}
	}
	for _, expression := range []string{`matches('[', '.')`, `'['.matches('.')`, `matches('[', pattern)`, `'['.matches(pattern)`} {
		program := check(t, runner, expression, celrun.Variable{Name: "pattern", Type: "string"}).Program
		if got, err := program.Eval(t.Context(), map[string]any{"pattern": "."}); err != nil || got != true {
			t.Errorf("Eval(%q) = %v, %v; want true", expression, got, err)
		}
	}
}

func TestCheckStopsCountingAtFirstExcessCodePoint(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	limits := celrun.Limits{MaxCodePoints: 4, MaxRecursion: 64, MaxNesting: 3}
	for _, expression := range []string{"😀1234", "😀1234" + strings.Repeat("Ж", 1000)} {
		checked, err := runner.Check(nil, expression, limits)
		want := celrun.Issue{
			Message: "expression code point size exceeds limit: size: 5, limit 4",
			Span:    celrun.Span{Start: 0, End: 2, Line: 1, Column: 1},
		}
		if err != nil || checked.Program != nil || len(checked.Issues) != 1 || checked.Issues[0] != want {
			t.Errorf("Check of %d bytes = %+v, %v; want %+v", len(expression), checked, err, want)
		}
	}
}

func TestEnvironmentCacheLimitProfiles(t *testing.T) {
	t.Parallel()
	user := celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3}
	render := celrun.Limits{MaxCodePoints: 1 << 20, MaxRecursion: 64, MaxNesting: 1}
	for _, profiles := range [][2]celrun.Limits{{render, user}, {user, render}} {
		runner := newRunner(t)
		variables := []celrun.Variable{{Name: "tag", Type: "string"}}
		for _, profile := range profiles {
			for _, test := range []struct {
				expr  string
				valid bool
			}{
				{`tag == "` + strings.Repeat("x", 9000) + `"`, profile == render},
				{`['x'].all(a, ['y'].all(b, tag == a + b))`, profile == user},
				{strings.Repeat(`tag != "x" && `, 3000) + "true", profile == render},
			} {
				checked, err := runner.Check(variables, test.expr, profile)
				if err != nil || (checked.Program != nil) != test.valid || (len(checked.Issues) == 0) != test.valid {
					t.Errorf("Check with %+v = program %t, issues %v, error %v; want valid %t",
						profile, checked.Program != nil, checked.Issues, err, test.valid)
				}
			}
		}
	}
}

func TestInvalidEnvironment(t *testing.T) {
	t.Parallel()
	runner := newRunner(t)
	limits := celrun.Limits{MaxCodePoints: 8192, MaxRecursion: 64, MaxNesting: 3}
	for _, variables := range [][]celrun.Variable{
		{{Name: "var", Type: "unknown"}},
		{{Name: "", Type: "bool"}},
		{{Name: "name", Type: "bool"}, {Name: "name", Type: "int"}},
	} {
		if got, err := runner.Check(variables, "true", limits); err == nil || len(got.Issues) != 0 {
			t.Errorf("Check(%v) = %+v, %v; want a configuration error", variables, got, err)
		}
	}
	if _, err := runner.Check(nil, "true", celrun.Limits{}); err == nil {
		t.Error("Check with zero limits succeeded")
	}
}

func TestConcurrentEval(t *testing.T) {
	t.Parallel()
	variables := []celrun.Variable{{Name: "threshold", Type: "int"}}
	checked := check(t, newRunner(t), `[1, 2, 3].exists(x, x >= threshold)`, variables...)
	var group sync.WaitGroup
	for i := range int64(32) {
		group.Go(func() {
			got, err := checked.Program.Eval(t.Context(), map[string]any{"threshold": i})
			if err != nil || got != (i <= 3) {
				t.Errorf("Eval(%d) = %v, %v; want %t", i, got, err, i <= 3)
			}
		})
	}
	group.Wait()
}
