// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/altessa-s/go-atlas/security/svgsanitize"
)

const openSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10">`

func svg(contents string) string { return openSVG + contents + "</svg>" }

func TestNamedColorAllowlist(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"red", "black", "none", "currentColor", "transparent", "rebeccapurple", "Red"} {
		t.Run("keep "+name, func(t *testing.T) {
			t.Parallel()
			got, _, err := svgsanitize.Sanitize([]byte(svg(`<rect fill="`+name+`" width="1" height="1"/>`)), svgsanitize.Limits{})
			if err != nil || !bytes.Contains(got, []byte(`fill="`+name+`"`)) {
				t.Fatalf("Sanitize = %s, %v", got, err)
			}
		})
	}
	for _, name := range []string{"style", "http", "href", "javascript", "expression", "ActiveBorder"} {
		t.Run("drop "+name, func(t *testing.T) {
			t.Parallel()
			raw := svg(`<rect fill="` + name + `" stroke="` + name + `" width="1" height="1"/>` +
				`<linearGradient><stop stop-color="` + name + `"/></linearGradient>`)
			got, _, err := svgsanitize.Sanitize([]byte(raw), svgsanitize.Limits{})
			if err != nil {
				t.Fatalf("Sanitize = %v", err)
			}
			if bytes.Contains(got, []byte(`="`+name+`"`)) {
				t.Fatalf("kept %q in %s", name, got)
			}
			if err := svgsanitize.Verify(got, svgsanitize.Limits{}); err != nil {
				t.Fatalf("Verify(output) = %v", err)
			}
		})
	}
}

func TestFilterAndVerify(t *testing.T) {
	t.Parallel()
	input := `<s:svg xmlns:s="http://www.w3.org/2000/svg" xmlns:f="urn:foreign" height="10" viewBox="0 0 10 10" width="10">
 <s:script id="bad">alert(1)<s:rect/></s:script><s:foreignObject/><s:style/><f:rect/>
 <s:g onload="alert(1)" style="fill:url(https://example.com)" f:fill="red" transform="translate(1 2)">
 <s:use href="#bad"><s:svg><s:path/></s:svg></s:use>
 <s:path stroke="red" fill="url(https://example.com/x)" d="M0,0 L2,2"/><!-- ignored -->text
 </s:g></s:svg>`
	want := `<?xml version="1.0" encoding="UTF-8"?>` + svg(`<g transform="translate(1 2)"><path d="M0,0 L2,2" stroke="red"/></g>`)
	clean, report, err := svgsanitize.Sanitize([]byte(input), svgsanitize.Limits{})
	if err != nil || string(clean) != want {
		t.Fatalf("Sanitize = %s, %v\nwant %s", clean, err, want)
	}
	if report != (svgsanitize.Report{RemovedElements: 8, RemovedAttributes: 8}) {
		t.Errorf("report = %+v", report)
	}
	if err := svgsanitize.Verify(clean, svgsanitize.Limits{}); err != nil {
		t.Errorf("Verify(canonical) = %v", err)
	}
	if err := svgsanitize.Verify([]byte(input), svgsanitize.Limits{}); !errors.Is(err, svgsanitize.ErrNotCanonical) {
		t.Errorf("Verify(input) = %v", err)
	}
}

func TestXMLDeclarationAndAspectRatio(t *testing.T) {
	t.Parallel()
	input := "<?xml\rversion='1.0'\rencoding='utf-8' standalone='yes'?>" +
		strings.Replace(svg("<rect/>"), "<svg ", `<svg preserveAspectRatio="defer xMidYMid meet" `, 1)
	got, report, err := svgsanitize.Sanitize([]byte(input), svgsanitize.Limits{})
	if err != nil || report.RemovedAttributes != 0 || !bytes.Contains(got, []byte(`preserveAspectRatio="defer xMidYMid meet"`)) {
		t.Fatalf("Sanitize = %q, %+v, %v", got, report, err)
	}
}

func TestReferences(t *testing.T) {
	t.Parallel()
	in := svg(`<defs><linearGradient id="g" fill="url(#g)"><stop offset="50%" stop-color="rgb(1,2,3)" stroke="url(#g)"/></linearGradient>
 <clipPath id="c" clip-path="url(#c)"><g><rect/></g><rect clip-path="url(#c)" fill="url(#g)"/></clipPath>
 <radialGradient id="g"/></defs>
 <rect id="box" fill="url(#g)" clip-path="url(#c)"/>
 <rect fill="url(#c)" stroke="url(#missing)" clip-path="url(#g)"/>
 <rect clip-path="url(#missing)"/>`)
	want := svg(`<defs><linearGradient id="atlas-svg-1"><stop offset="50%" stop-color="rgb(1,2,3)"/></linearGradient>` +
		`<clipPath id="atlas-svg-2"><rect/></clipPath><radialGradient/></defs>` +
		`<rect fill="url(#atlas-svg-1)" clip-path="url(#atlas-svg-2)"/><rect/><rect/>`)
	clean, _, err := svgsanitize.Sanitize([]byte(in), svgsanitize.Limits{})
	if err != nil || !strings.HasSuffix(string(clean), want) {
		t.Fatalf("Sanitize = %s, %v\nwant suffix %s", clean, err, want)
	}
}

func TestReject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, src string
		limits    svgsanitize.Limits
		want      error
	}{
		{name: "malformed", src: svg(`<rect></g>`), want: svgsanitize.ErrMalformed},
		{name: "attribute separation", src: svg(`<rect x="1"y="2"/>`), want: svgsanitize.ErrMalformed},
		{name: "invalid qualified name", src: svg(`<r:1 xmlns:r="urn:test"/><rect/>`), want: svgsanitize.ErrMalformed},
		{name: "multiple roots", src: svg(`<rect/>`) + svg(`<rect/>`), want: svgsanitize.ErrMalformed},
		{name: "duplicate attribute", src: svg(`<rect x="1" x="2"/>`), want: svgsanitize.ErrMalformed},
		{name: "duplicate expanded attribute", src: svg(`<rect xmlns:a="urn:x" xmlns:b="urn:x" a:x="1" b:x="2"/>`), want: svgsanitize.ErrMalformed},
		{name: "undeclared prefix", src: svg(`<f:rect/>`), want: svgsanitize.ErrMalformed},
		{name: "unbound prefix resembles namespace", src: svg(`<f:rect xmlns:f="f" g:x="1"/>`), want: svgsanitize.ErrMalformed},
		{name: "trailing content", src: svg(`<rect/>`) + `<![CDATA[ ]]>`, want: svgsanitize.ErrMalformed},
		{name: "surrogate attribute reference", src: svg(`<rect fill="&#xD800;"/>`), want: svgsanitize.ErrMalformed},
		{name: "surrogate text reference", src: svg(`<rect/>&#57343;`), want: svgsanitize.ErrMalformed},
		{name: "invalid character", src: svg("<rect/>\x01"), want: svgsanitize.ErrMalformed},
		{name: "directive", src: `<!DOCTYPE svg [<!ENTITY x SYSTEM "https://example.com/entity">]>` + svg(`<rect/>`), want: svgsanitize.ErrDirective},
		{name: "entity", src: svg(`<rect x="&external;"/>`), want: svgsanitize.ErrMalformed},
		{name: "processing instruction", src: svg(`<rect/><?example attribute="value"?>`), want: svgsanitize.ErrDirective},
		{name: "misplaced declaration", src: svg(`<rect/><?xml version="1.0"?>`), want: svgsanitize.ErrDirective},
		{name: "namespace", src: `<svg viewBox="0 0 1 1"><rect/></svg>`, want: svgsanitize.ErrRoot},
		{name: "viewBox", src: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10001 1"><rect/></svg>`, want: svgsanitize.ErrViewBox},
		{name: "elements", src: svg(`<rect/><ignored><rect/></ignored>`), limits: svgsanitize.Limits{MaxElements: 3}, want: svgsanitize.ErrElements},
		{name: "hard element limit", src: svg(strings.Repeat("<rect/>", 5000)), limits: svgsanitize.Limits{MaxElements: 6000}, want: svgsanitize.ErrElements},
		{name: "depth", src: svg(strings.Repeat("<ignored>", 32) + "<rect/>" + strings.Repeat("</ignored>", 32)), want: svgsanitize.ErrDepth},
		{name: "attribute", src: svg(`<ignored x="` + strings.Repeat("a", 65537) + `"/><rect/>`), want: svgsanitize.ErrAttributeTooLarge},
		{name: "path commands", src: svg(`<path d="` + strings.Repeat("M", 20001) + `"/>`), want: svgsanitize.ErrGeometry},
		{name: "implicit path commands", src: svg(`<path d="H` + strings.Repeat("1 ", 20001) + `"/>`), want: svgsanitize.ErrGeometry},
		{name: "polygon points", src: svg(`<polygon points="` + strings.Repeat("0 0 ", 10001) + `"/><polygon points="` +
			strings.Repeat("0 0 ", 10000) + `"/>`), want: svgsanitize.ErrGeometry},
		{name: "geometry bytes", src: svg(strings.Repeat(`<path d="M`+strings.Repeat(" ", 65534)+`"/>`, 5)), want: svgsanitize.ErrGeometry},
		{name: "gradients", src: svg(strings.Repeat("<linearGradient/>", 65) + "<rect/>"), want: svgsanitize.ErrGradients},
		{name: "stops", src: svg("<linearGradient>" + strings.Repeat("<stop/>", 33) + "</linearGradient><rect/>"), want: svgsanitize.ErrStops},
		{name: "clip paths", src: svg(strings.Repeat("<clipPath/>", 65) + "<rect/>"), want: svgsanitize.ErrClipPaths},
		{name: "no drawable", src: svg(`<defs><rect/></defs><use href="https://example.com"/>`), want: svgsanitize.ErrNoDrawable},
		{name: "input limit", src: svg(`<rect/>`), limits: svgsanitize.Limits{MaxBytes: 10}, want: svgsanitize.ErrTooLarge},
		{name: "output limit", src: svg(`<rect/>`), limits: svgsanitize.Limits{MaxBytes: len(svg(`<rect/>`))}, want: svgsanitize.ErrTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, report, err := svgsanitize.Sanitize([]byte(tc.src), tc.limits)
			if !errors.Is(err, tc.want) || got != nil || report != (svgsanitize.Report{}) {
				t.Fatalf("Sanitize = %q, %+v, %v, want %v", got, report, err, tc.want)
			}
			if err := svgsanitize.Verify([]byte(tc.src), tc.limits); !errors.Is(err, tc.want) {
				t.Errorf("Verify = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestNumbers(t *testing.T) {
	t.Parallel()
	for _, invalid := range []string{"NaN", "Infinity", "1e999", "1e-999", "0e999", "1000001", "0000000000001"} {
		t.Run(invalid, func(t *testing.T) {
			t.Parallel()
			in := svg(fmt.Sprintf(`<path x="%[1]spx" offset="%[1]s%%" d="M0 %[1]s" points="0 %[1]s" transform="translate(0 %[1]s)"
    gradientTransform="scale(%[1]s)" fill="rgb(0,0,%[1]s)" stroke="rgba(0,0,0,%[1]s)" stop-color="rgb(%[1]s,0,0)"
    stroke-dasharray="1,%[1]s" viewBox="0 0 1 %[1]s"/>`, invalid))
			got, report, err := svgsanitize.Sanitize([]byte(in), svgsanitize.Limits{})
			if err != nil || report.RemovedAttributes != 11 || !bytes.HasSuffix(got, []byte(svg("<path/>"))) {
				t.Fatalf("invalid %s: Sanitize = %s, %+v, %v", invalid, got, report, err)
			}
			root := strings.Replace(svg("<path/>"), "0 0 10 10", "0 0 10 "+invalid, 1)
			if _, _, err := svgsanitize.Sanitize([]byte(root), svgsanitize.Limits{}); !errors.Is(err, svgsanitize.ErrViewBox) {
				t.Errorf("invalid %s: root viewBox = %v", invalid, err)
			}
		})
	}
}

func TestRemoveUnboundedDashPatterns(t *testing.T) {
	t.Parallel()
	const decl = `<?xml version="1.0" encoding="UTF-8"?>`
	const path = `<path d="M0 0H10" stroke="red"/>`
	for _, tc := range []struct{ name, in, want string }{
		{"direct", `<path d="M0 0H10" stroke="red" stroke-dasharray="1e-20 1e-20"/>`, path},
		{"inherited", `<g stroke-dasharray="1e-20 1e-20">` + path + `</g>`, `<g>` + path + `</g>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := []byte(decl + svg(tc.in))
			if err := svgsanitize.Verify(in, svgsanitize.Limits{}); !errors.Is(err, svgsanitize.ErrNotCanonical) {
				t.Errorf("Verify = %v, want ErrNotCanonical", err)
			}
			got, report, err := svgsanitize.Sanitize(in, svgsanitize.Limits{})
			if want := decl + svg(tc.want); err != nil || string(got) != want || report.RemovedAttributes != 1 {
				t.Errorf("Sanitize = %q, %+v, %v, want %q with one removed attribute", got, report, err, want)
			}
		})
	}
}

func TestClipPathChildPaintReference(t *testing.T) {
	t.Parallel()
	raw := svg(`<defs><linearGradient id="g"/><clipPath id="c"><rect fill="url(#g)" stroke="url(#g)" width="1" height="1"/></clipPath></defs><rect clip-path="url(#c)" width="1" height="1"/>`)
	got, _, err := svgsanitize.Sanitize([]byte(raw), svgsanitize.Limits{})
	if err != nil || strings.Contains(string(got), `fill="url(`) || strings.Contains(string(got), `stroke="url(`) || !strings.Contains(string(got), `clip-path="url(#atlas-svg-2)"`) {
		t.Fatalf("Sanitize = %s, %v", got, err)
	}
}

func TestClipPathPaintReferences(t *testing.T) {
	t.Parallel()
	const decl = `<?xml version="1.0" encoding="UTF-8"?>`
	in := []byte(decl + openSVG + `<defs><linearGradient id="paint"/>` +
		`<clipPath id="clip" fill="url(#paint)" stroke="url(#paint)"><rect fill="red"/></clipPath></defs>` +
		`<rect fill="url(#paint)" clip-path="url(#clip)"/></svg>`)
	if err := svgsanitize.Verify(in, svgsanitize.Limits{}); !errors.Is(err, svgsanitize.ErrNotCanonical) {
		t.Errorf("Verify = %v, want ErrNotCanonical", err)
	}
	got, report, err := svgsanitize.Sanitize(in, svgsanitize.Limits{})
	want := decl + openSVG + `<defs><linearGradient id="atlas-svg-1"/>` +
		`<clipPath id="atlas-svg-2"><rect fill="red"/></clipPath></defs>` +
		`<rect fill="url(#atlas-svg-1)" clip-path="url(#atlas-svg-2)"/></svg>`
	if err != nil || string(got) != want || report.RemovedAttributes != 2 {
		t.Errorf("Sanitize = %q, %+v, %v, want %q with two removed attributes", got, report, err, want)
	}
}

func TestLiteralAndValidXMLReferences(t *testing.T) {
	t.Parallel()
	in := svg(`<rect fill="r&#x65;&#100;"/><!-- &#xD800; --><![CDATA[&#55296;]]>&amp;#xD800;&#xFFFD;&#x10000;`)
	got, _, err := svgsanitize.Sanitize([]byte(in), svgsanitize.Limits{})
	if err != nil || !strings.HasSuffix(string(got), svg(`<rect fill="red"/>`)) {
		t.Errorf("Sanitize = %q, %v", got, err)
	}
}
