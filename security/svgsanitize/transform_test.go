// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/altessa-s/go-atlas/security/svgsanitize"
)

func TestTransformMagnitude(t *testing.T) {
	t.Parallel()
	const scale = "scale(1000000) "
	nested := strings.Repeat(`<g transform="scale(1000000)">`, 30) +
		`<rect width="1" height="1"/>` + strings.Repeat("</g>", 30)
	for _, tc := range []struct {
		name      string
		body      string
		rootExtra string
		needle    string
		wantCount int
	}{
		{
			name:      "chained scales",
			body:      `<rect width="1" height="1" transform="` + strings.Repeat(scale, 60) + `"/>`,
			needle:    "scale(1000000)",
			wantCount: 0,
		},
		{
			name:      "scientific scales",
			body:      `<rect width="1" height="1" transform="` + strings.Repeat("scale(1e6) ", 7) + `"/>`,
			needle:    "scale(1e6)",
			wantCount: 0,
		},
		{
			name:      "nested groups",
			body:      nested,
			needle:    "scale(1000000)",
			wantCount: 1,
		},
		{
			name:      "skewX right angle",
			body:      `<rect width="1" height="1" transform="skewX(90)"/>`,
			needle:    "skewX",
			wantCount: 0,
		},
		{
			name:      "skewY negative right angle",
			body:      `<rect width="1" height="1" transform="skewY(-90)"/>`,
			needle:    "skewY",
			wantCount: 0,
		},
		{
			name:      "skewX three quadrants",
			body:      `<rect width="1" height="1" transform="skewX(270)"/>`,
			needle:    "skewX",
			wantCount: 0,
		},
		{
			name:      "gradientTransform chain",
			body:      `<defs><linearGradient gradientTransform="` + strings.Repeat(scale, 8) + `"/></defs><rect fill="black" width="1" height="1"/>`,
			needle:    "gradientTransform",
			wantCount: 0,
		},
		{
			name:      "three nested moderate scales",
			body:      `<g transform="scale(1000)"><g transform="scale(1000)"><g transform="scale(1000)"><rect width="1" height="1"/></g></g></g>`,
			needle:    "scale(1000)",
			wantCount: 2,
		},
		{
			name:      "root transform chain",
			rootExtra: ` transform="` + strings.TrimSpace(strings.Repeat(scale, 4)) + `"`,
			body:      `<rect width="1" height="1"/>`,
			needle:    "scale(1000000)",
			wantCount: 0,
		},
		{
			name:      "matrix product",
			body:      `<rect width="1" height="1" transform="matrix(1000000 0 0 1000000 0 0) matrix(1000000 0 0 1000000 0 0)"/>`,
			needle:    "matrix",
			wantCount: 0,
		},
		{
			name:      "translate sum",
			body:      `<rect width="1" height="1" transform="translate(1000000) translate(1000000)"/>`,
			needle:    "translate",
			wantCount: 0,
		},
		{
			name:      "comma separated scales",
			body:      `<rect width="1" height="1" transform="scale(1000000),scale(1000000)"/>`,
			needle:    "scale(1000000)",
			wantCount: 0,
		},
		{
			name:      "rotate around a far center",
			body:      `<rect width="1" height="1" transform="rotate(180 1000000 1000000)"/>`,
			needle:    "rotate",
			wantCount: 0,
		},
		{
			name:      "near singular skewX",
			body:      `<rect width="1" height="1" transform="skewX(89.999999)"/>`,
			needle:    "skewX",
			wantCount: 0,
		},
		{
			name:      "near singular skewY",
			body:      `<rect width="1" height="1" transform="skewY(90.0000001)"/>`,
			needle:    "skewY",
			wantCount: 0,
		},
		{
			name:      "seventeen unit translates",
			body:      `<rect width="1" height="1" transform="` + strings.Repeat("translate(1) ", 17) + `"/>`,
			needle:    "translate",
			wantCount: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := strings.Replace(svg(tc.body), "<svg ", "<svg"+tc.rootExtra+" ", 1)
			got, _, err := svgsanitize.Sanitize([]byte(raw), svgsanitize.Limits{})
			if err != nil {
				t.Fatalf("Sanitize = %v", err)
			}
			if count := strings.Count(string(got), tc.needle); count != tc.wantCount {
				t.Fatalf("count of %q = %d, want %d\n%s", tc.needle, count, tc.wantCount, got)
			}
			if err := svgsanitize.Verify(got, svgsanitize.Limits{}); err != nil {
				t.Fatalf("Verify(output) = %v", err)
			}
			if bytes.Equal(got, []byte(raw)) {
				t.Fatal("attack input was already canonical")
			}
		})
	}
}

func TestLegalTransforms(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, want string }{
		{name: "scale then translate", body: `<rect width="1" height="1" transform="scale(2) translate(3,4)"/>`, want: `transform="scale(2) translate(3,4)"`},
		{name: "newline separated", body: "<rect width=\"1\" height=\"1\" transform=\"scale(2)\ntranslate(1,1)\"/>", want: `transform="scale(2)&#xA;translate(1,1)"`},
		{name: "skew forty five", body: `<rect width="1" height="1" transform="skewX(45) skewY(45)"/>`, want: `transform="skewX(45) skewY(45)"`},
		{name: "single max scale", body: `<rect width="1" height="1" transform="scale(1000000)"/>`, want: `transform="scale(1000000)"`},
		{name: "two nested scales", body: `<g transform="scale(1000)"><rect width="1" height="1" transform="scale(1000)"/></g>`, want: `transform="scale(1000)"`},
		{name: "sixteen translates", body: `<rect width="1" height="1" transform="` + strings.Repeat("translate(1) ", 15) + `translate(1)"/>`, want: "translate(1)"},
		{name: "rotate", body: `<rect width="1" height="1" transform="rotate(45)"/>`, want: `transform="rotate(45)"`},
		{name: "scale pair", body: `<rect width="1" height="1" transform="scale(2,3)"/>`, want: `transform="scale(2,3)"`},
		{name: "gradient", body: `<defs><linearGradient gradientTransform="rotate(10) scale(2)"/></defs><rect width="1" height="1"/>`, want: `gradientTransform="rotate(10) scale(2)"`},
		{name: "matrix", body: `<rect width="1" height="1" transform="matrix(1 0 0 1 10 20)"/>`, want: `transform="matrix(1 0 0 1 10 20)"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, _, err := svgsanitize.Sanitize([]byte(svg(tc.body)), svgsanitize.Limits{})
			if err != nil || !bytes.Contains(got, []byte(tc.want)) {
				t.Fatalf("Sanitize = %s, %v", got, err)
			}
		})
	}
}
