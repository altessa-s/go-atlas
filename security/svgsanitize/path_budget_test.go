// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/altessa-s/go-atlas/security/svgsanitize"
)

func TestPathBudgetBypass(t *testing.T) {
	t.Parallel()
	numbers := strings.Repeat("1 ", 30000)
	for _, tc := range []struct{ name, d string }{
		{name: "numbers after closepath", d: "M0 0 Z " + numbers},
		{name: "numbers before moveto", d: numbers + "M0 0"},
		{name: "numbers in a rejected arc", d: "M0 0 A " + strings.Repeat("2 ", 20001)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := svg(`<path d="` + tc.d + `"/>`)
			got, report, err := svgsanitize.Sanitize([]byte(raw), svgsanitize.Limits{})
			if !errors.Is(err, svgsanitize.ErrGeometry) || got != nil || report != (svgsanitize.Report{}) {
				t.Fatalf("Sanitize = %q, %+v, %v", got, report, err)
			}
		})
	}
}

func TestPathGrammar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, want string
		drop             bool
	}{
		{name: "closepath with a number", body: `<path d="M0 0 Z 9"/>`, want: "<path/>", drop: true},
		{name: "number before moveto", body: `<path d="9 M0 0"/>`, want: "<path/>", drop: true},
		{name: "invalid arc flag", body: `<path d="M0 0 A1 2 3 2 1 4 5"/>`, want: "<path/>", drop: true},
		{name: "arc flag nine", body: `<path d="M0 0 A1 2 3 9 1 4 5"/>`, want: "<path/>", drop: true},
		{name: "arc flag dot", body: `<path d="M0 0A1 2 3 .0 1 4 5"/>`, want: "<path/>", drop: true},
		{name: "incomplete line", body: `<path d="M0 0 L1"/>`, want: "<path/>", drop: true},
		{name: "bare lineto", body: `<path d="L0 0"/>`, want: "<path/>", drop: true},
		{name: "incomplete curve", body: `<path d="M0 0 C1 2 3 4 5"/>`, want: "<path/>", drop: true},
		{name: "incomplete smooth", body: `<path d="M0 0 S1 2 3"/>`, want: "<path/>", drop: true},
		{name: "incomplete quadratic", body: `<path d="M0 0 Q1 2 3"/>`, want: "<path/>", drop: true},
		{name: "incomplete smooth quadratic", body: `<path d="M0 0 T1"/>`, want: "<path/>", drop: true},
		{name: "bare horizontal", body: `<path d="H1"/>`, want: "<path/>", drop: true},
		{name: "odd polygon", body: `<polygon points="0 0 1"/>`, want: "<polygon/>", drop: true},
		{name: "odd polyline", body: `<polyline points="0 1 2"/>`, want: "<polyline/>", drop: true},
		{name: "line and closepath", body: `<path d="M0 0 L1 1 Z"/>`, want: `d="M0 0 L1 1 Z"`},
		{name: "implicit lineto", body: `<path d="M0 0 1 1"/>`, want: `d="M0 0 1 1"`},
		{name: "relative commands", body: `<path d="m0 0 l1 1 h2 v3 z"/>`, want: `d="m0 0 l1 1 h2 v3 z"`},
		{name: "second moveto", body: `<path d="M0 0 Z M1 1 Z"/>`, want: `d="M0 0 Z M1 1 Z"`},
		{name: "horizontal and vertical", body: `<path d="M0 0H1 V2"/>`, want: `d="M0 0H1 V2"`},
		{name: "curve", body: `<path d="M0 0 C1 2 3 4 5 6"/>`, want: `d="M0 0 C1 2 3 4 5 6"`},
		{name: "smooth curve", body: `<path d="M0 0 S1 2 3 4"/>`, want: `d="M0 0 S1 2 3 4"`},
		{name: "quadratic", body: `<path d="M0 0 Q1 2 3 4"/>`, want: `d="M0 0 Q1 2 3 4"`},
		{name: "smooth quadratic", body: `<path d="M0 0 T1 2"/>`, want: `d="M0 0 T1 2"`},
		{name: "compact arc", body: `<path d="M0 0A1 2 3 014 5"/>`, want: `d="M0 0A1 2 3 014 5"`},
		{name: "arc", body: `<path d="M0 0 A1 2 3 0 1 4 5"/>`, want: `d="M0 0 A1 2 3 0 1 4 5"`},
		{name: "even points", body: `<polygon points="0 0 1 1"/>`, want: `points="0 0 1 1"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, _, err := svgsanitize.Sanitize([]byte(svg(tc.body)), svgsanitize.Limits{})
			if err != nil || !strings.Contains(string(got), tc.want) {
				t.Fatalf("Sanitize = %s, %v", got, err)
			}
			if tc.drop && (strings.Contains(string(got), `d="`) || strings.Contains(string(got), `points="`)) {
				t.Fatalf("kept geometry in %s", got)
			}
		})
	}
}
