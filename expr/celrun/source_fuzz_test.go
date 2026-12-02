// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/altessa-s/go-atlas/expr/celrun"
)

func FuzzCheckSpans(f *testing.F) {
	for _, expression := range []string{`'Ж😀' == missing`, `true 😀`, "true &&\n", `['😀'].exists(s, s == 'Ж')`, ""} {
		f.Add(expression)
	}
	runner := newRunner(f)
	limits := celrun.Limits{MaxCodePoints: 1024, MaxRecursion: 64, MaxNesting: 3}
	f.Fuzz(func(t *testing.T, expression string) {
		if !utf8.ValidString(expression) || len(expression) > 4096 {
			t.Skip()
		}
		checked, err := runner.Check(nil, expression, limits)
		if err != nil || (checked.Program == nil) != (len(checked.Issues) != 0) {
			t.Fatalf("Check = %+v, %v; want a program or issues", checked, err)
		}
		locations := map[int][2]int{0: {1, 1}}
		offset, line, column := 0, 1, 1
		for _, r := range expression {
			width := utf16.RuneLen(r)
			offset += width
			column += width
			if r == '\n' {
				line++
				column = 1
			}
			locations[offset] = [2]int{line, column}
		}
		for _, issue := range checked.Issues {
			assertSpan(t, locations, issue.Span)
		}
		for _, literal := range checked.Literals {
			assertSpan(t, locations, literal.Span)
		}
	})
}

func assertSpan(t testing.TB, locations map[int][2]int, span celrun.Span) {
	t.Helper()
	if got, ok := locations[span.Start]; !ok || got != [2]int{span.Line, span.Column} {
		t.Errorf("span start %+v disagrees with source location %v", span, got)
	}
	if _, ok := locations[span.End]; !ok || span.End < span.Start {
		t.Errorf("span end is outside the source or splits a code point: %+v", span)
	}
}
