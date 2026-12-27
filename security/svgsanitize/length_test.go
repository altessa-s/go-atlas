// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize_test

import (
	"strings"
	"testing"

	"github.com/altessa-s/go-atlas/security/svgsanitize"
)

func TestLengthValidation(t *testing.T) {
	t.Parallel()
	const attack = `<path d="M0 0 L1 0 L0 0.0001" stroke="black" stroke-width="1000000" stroke-linejoin="miter" stroke-miterlimit="1000000" opacity="500px"/>`
	got, _, err := svgsanitize.Sanitize([]byte(svg(attack)), svgsanitize.Limits{})
	if err != nil {
		t.Fatalf("Sanitize = %v", err)
	}
	for _, gone := range []string{"stroke-width", "stroke-miterlimit", "opacity"} {
		if strings.Contains(string(got), gone) {
			t.Errorf("kept %s in %s", gone, got)
		}
	}
	for _, kept := range []string{`stroke="black"`, `stroke-linejoin="miter"`, `d="M0 0 L1 0 L0 0.0001"`} {
		if !strings.Contains(string(got), kept) {
			t.Errorf("missing %s in %s", kept, got)
		}
	}
}

func TestPercentageResolution(t *testing.T) {
	t.Parallel()
	const open = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10000 10000">`
	attack := open + `<path d="M0 0 L1 0 L0 0.0001" stroke="black" stroke-width="10000%" stroke-linejoin="miter" stroke-miterlimit="100"/>` +
		`<rect width="1000000%" height="1000000%"/></svg>`
	got, _, err := svgsanitize.Sanitize([]byte(attack), svgsanitize.Limits{})
	if err != nil {
		t.Fatalf("Sanitize = %v", err)
	}
	for _, gone := range []string{`stroke-width=`, `width=`, `height=`} {
		if strings.Contains(string(got), gone) {
			t.Errorf("kept %s in %s", gone, got)
		}
	}
	for _, kept := range []string{`stroke="black"`, `stroke-linejoin="miter"`, `stroke-miterlimit="100"`} {
		if !strings.Contains(string(got), kept) {
			t.Errorf("missing %s in %s", kept, got)
		}
	}
	for _, tc := range []struct {
		name, body, needle string
		keep               bool
	}{
		{name: "stroke width percent ceiling", body: `<rect stroke-width="100%" width="1" height="1"/>`, needle: `stroke-width="100%"`, keep: true},
		{name: "stroke width percent over ceiling", body: `<rect stroke-width="101%" width="1" height="1"/>`, needle: "stroke-width", keep: false},
		{name: "stroke width user ceiling", body: `<rect stroke-width="10000" width="1" height="1"/>`, needle: `stroke-width="10000"`, keep: true},
		{name: "stroke width px ceiling", body: `<rect stroke-width="10000px" width="1" height="1"/>`, needle: `stroke-width="10000px"`, keep: true},
		{name: "width percent ceiling", body: `<rect width="10000%" height="1"/>`, needle: `width="10000%"`, keep: true},
		{name: "width percent over ceiling", body: `<rect width="10001%" height="1"/>`, needle: `width=`, keep: false},
		{name: "height percent over ceiling", body: `<rect width="1" height="1000000%"/>`, needle: `height=`, keep: false},
		{name: "radius percent ceiling", body: `<circle r="10000%"/>`, needle: `r="10000%"`, keep: true},
		{name: "radius percent over ceiling", body: `<circle r="10001%"/>`, needle: `r=`, keep: false},
		{name: "rx percent over ceiling", body: `<rect rx="1000000%" width="1" height="1"/>`, needle: `rx=`, keep: false},
		{name: "ry percent over ceiling", body: `<ellipse ry="1000000%" rx="1"/>`, needle: `ry=`, keep: false},
		{name: "negative coordinate percent ceiling", body: `<rect x="-10000%" width="1" height="1"/>`, needle: `x="-10000%"`, keep: true},
		{name: "negative coordinate percent over ceiling", body: `<rect x="-10001%" width="1" height="1"/>`, needle: `x="-10001%"`, keep: false},
		{name: "dash offset percent over ceiling", body: `<path d="M0 0 H1" stroke-dashoffset="1000000%"/>`, needle: "stroke-dashoffset", keep: false},
		{name: "dash offset percent ceiling", body: `<path d="M0 0 H1" stroke-dashoffset="-10000%"/>`, needle: `stroke-dashoffset="-10000%"`, keep: true},
		{name: "gradient focal percent", body: `<radialGradient fx="1000000%" fy="10000%"/><rect width="1" height="1"/>`, needle: `fx=`, keep: false},
		{name: "gradient end percent ceiling", body: `<linearGradient x2="10000%" y2="-10000%"/><rect width="1" height="1"/>`, needle: `x2="10000%"`, keep: true},
		{name: "opacity percent stays unitless", body: `<rect opacity="100%" width="1" height="1"/>`, needle: `opacity="100%"`, keep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, _, err := svgsanitize.Sanitize([]byte(open+tc.body+"</svg>"), svgsanitize.Limits{})
			if err != nil {
				t.Fatalf("Sanitize = %v", err)
			}
			if strings.Contains(string(got), tc.needle) != tc.keep {
				t.Fatalf("keep %v, output %s", tc.keep, got)
			}
		})
	}
}

func TestLengthClasses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, needle string
		keep               bool
	}{
		{name: "stroke width ceiling", body: `<rect stroke-width="10000" width="1" height="1"/>`, needle: `stroke-width="10000"`, keep: true},
		{name: "stroke width over ceiling", body: `<rect stroke-width="10001" width="1" height="1"/>`, needle: "stroke-width", keep: false},
		{name: "negative stroke width", body: `<rect stroke-width="-1" width="1" height="1"/>`, needle: "stroke-width", keep: false},
		{name: "zero stroke width", body: `<rect stroke-width="0" width="1" height="1"/>`, needle: `stroke-width="0"`, keep: true},
		{name: "stroke width px", body: `<rect stroke-width="10px" width="1" height="1"/>`, needle: `stroke-width="10px"`, keep: true},
		{name: "miter ceiling", body: `<path d="M0 0 L1 0" stroke-miterlimit="100"/>`, needle: `stroke-miterlimit="100"`, keep: true},
		{name: "miter floor", body: `<path d="M0 0 L1 0" stroke-miterlimit="1"/>`, needle: `stroke-miterlimit="1"`, keep: true},
		{name: "miter below floor", body: `<path d="M0 0 L1 0" stroke-miterlimit="0.9"/>`, needle: "stroke-miterlimit", keep: false},
		{name: "miter with px", body: `<path d="M0 0 L1 0" stroke-miterlimit="4px"/>`, needle: "stroke-miterlimit", keep: false},
		{name: "miter percent", body: `<path d="M0 0 L1 0" stroke-miterlimit="4%"/>`, needle: "stroke-miterlimit", keep: false},
		{name: "opacity unit", body: `<rect opacity="1" width="1" height="1"/>`, needle: `opacity="1"`, keep: true},
		{name: "opacity zero", body: `<rect opacity="0" width="1" height="1"/>`, needle: `opacity="0"`, keep: true},
		{name: "opacity percent", body: `<rect opacity="12%" width="1" height="1"/>`, needle: `opacity="12%"`, keep: true},
		{name: "opacity full percent", body: `<rect opacity="100%" width="1" height="1"/>`, needle: `opacity="100%"`, keep: true},
		{name: "opacity over percent", body: `<rect opacity="101%" width="1" height="1"/>`, needle: "opacity", keep: false},
		{name: "opacity px", body: `<rect opacity="1px" width="1" height="1"/>`, needle: "opacity", keep: false},
		{name: "opacity over one", body: `<rect opacity="1.1" width="1" height="1"/>`, needle: "opacity", keep: false},
		{name: "negative opacity", body: `<rect opacity="-0.1" width="1" height="1"/>`, needle: "opacity", keep: false},
		{name: "fill opacity", body: `<rect fill-opacity="50%" width="1" height="1"/>`, needle: `fill-opacity="50%"`, keep: true},
		{name: "stroke opacity px", body: `<rect stroke-opacity="1px" width="1" height="1"/>`, needle: "stroke-opacity", keep: false},
		{name: "stop opacity", body: `<linearGradient><stop stop-opacity="0%"/></linearGradient><rect width="1" height="1"/>`, needle: `stop-opacity="0%"`, keep: true},
		{name: "offset unit", body: `<linearGradient><stop offset="1"/></linearGradient><rect width="1" height="1"/>`, needle: `offset="1"`, keep: true},
		{name: "offset percent", body: `<linearGradient><stop offset="50%"/></linearGradient><rect width="1" height="1"/>`, needle: `offset="50%"`, keep: true},
		{name: "offset over one", body: `<linearGradient><stop offset="2"/></linearGradient><rect width="1" height="1"/>`, needle: "offset", keep: false},
		{name: "offset px", body: `<linearGradient><stop offset="50px"/></linearGradient><rect width="1" height="1"/>`, needle: "offset", keep: false},
		{name: "negative offset percent", body: `<linearGradient><stop offset="-1%"/></linearGradient><rect width="1" height="1"/>`, needle: "offset", keep: false},
		{name: "negative width", body: `<rect width="-1" height="1"/>`, needle: `width=`, keep: false},
		{name: "negative height", body: `<rect width="1" height="-5px"/>`, needle: `height=`, keep: false},
		{name: "negative radius", body: `<circle r="-1"/>`, needle: `r=`, keep: false},
		{name: "negative rx", body: `<rect rx="-1" width="1" height="1"/>`, needle: `rx=`, keep: false},
		{name: "negative ry", body: `<rect ry="-1" width="1" height="1"/>`, needle: `ry=`, keep: false},
		{name: "negative x", body: `<rect x="-1" width="1" height="1"/>`, needle: `x="-1"`, keep: true},
		{name: "negative x px", body: `<rect x="-1px" width="1" height="1"/>`, needle: `x="-1px"`, keep: true},
		{name: "far y", body: `<rect y="1000000" width="1" height="1"/>`, needle: `y="1000000"`, keep: true},
		{name: "negative dash offset", body: `<path d="M0 0 H1" stroke-dashoffset="-2"/>`, needle: `stroke-dashoffset="-2"`, keep: true},
		{name: "fractional opacity", body: `<rect opacity="1e-1" width="1" height="1"/>`, needle: `opacity="1e-1"`, keep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, _, err := svgsanitize.Sanitize([]byte(svg(tc.body)), svgsanitize.Limits{})
			if err != nil {
				t.Fatalf("Sanitize = %v", err)
			}
			if strings.Contains(string(got), tc.needle) != tc.keep {
				t.Fatalf("keep %v, output %s", tc.keep, got)
			}
		})
	}
}
