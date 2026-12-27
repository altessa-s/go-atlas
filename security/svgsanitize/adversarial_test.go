// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize

import (
	"strings"
	"testing"
)

func TestAdversarialCorpus(t *testing.T) {
	t.Parallel()
	const open = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10">`
	const wide = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10000 10000">`
	const rect = `<rect width="1" height="1"/>`
	const huge = "scale(1000000) "
	for _, tc := range []struct {
		name, src   string
		reject      bool
		absent      string
		limitNeedle string
		limitCount  int
	}{
		{name: "anchor", src: open + `<a href="javascript:alert(1)">x</a>` + rect + `</svg>`},
		{name: "animation", src: open + `<animate attributeName="href" to="javascript:alert(1)"/><set attributeName="onclick" to="alert(1)"/><animateTransform attributeName="transform" to="scale(9)"/>` + rect + `</svg>`},
		{name: "image", src: open + `<image href="data:image/svg+xml;base64,PHN2Zy8+"/><feImage href="https://evil.example/a"/>` + rect + `</svg>`},
		{name: "filter and switch", src: open + `<filter><feImage href="data:text/plain,x"/></filter><switch><foreignObject/></switch>` + rect + `</svg>`},
		{name: "xlink newline script", src: `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10"><rect width="1" height="1" xlink:href="java&#x0A;script:alert(1)"/></svg>`},
		{name: "style import", src: open + `<style>@import "http://evil.example/a";</style>` + rect + `</svg>`},
		{name: "script", src: open + `<script>alert(1)</script>` + rect + `</svg>`},
		{name: "handler", src: open + `<rect width="1" height="1" onclick="alert(1)" onload="alert(1)"/>` + `</svg>`},
		{name: "namespace switch", src: open + `<g xmlns="http://www.w3.org/1999/xhtml"><rect onclick="alert(1)"/></g>` + rect + `</svg>`},
		{name: "utf-16 bom", src: "\xff\xfe" + open + rect + `</svg>`, reject: true},
		{name: "nul", src: open + "<rect width=\"1\" height=\"1\">\x00</rect></svg>", reject: true},
		{
			name:   "masked scale chain",
			src:    open + `<rect width="1" height="1" transform="scale(1e-37) ` + strings.Repeat(huge, 7) + `"/>` + `</svg>`,
			absent: "scale(1000000)",
		},
		{
			name:        "masked nested scales",
			src:         open + `<g transform="scale(0)">` + strings.Repeat(`<g transform="scale(1000000)">`, 29) + rect + strings.Repeat("</g>", 30) + `</svg>`,
			limitNeedle: "scale(1000000)",
			limitCount:  1,
		},
		{
			name:   "percentage stroke and size",
			src:    wide + `<path d="M0 0 L1 0 L0 0.0001" stroke="black" stroke-width="10000%" stroke-linejoin="miter" stroke-miterlimit="100"/><rect width="1000000%" height="1000000%"/></svg>`,
			absent: "10000%",
		},
		{name: "color style", src: open + `<rect fill="style" width="1" height="1"/></svg>`, absent: `fill="style"`},
		{name: "color http", src: open + `<rect fill="http" stroke="http" width="1" height="1"/></svg>`, absent: `="http"`},
		{name: "color href", src: open + `<rect fill="href" width="1" height="1"/><linearGradient><stop stop-color="href"/></linearGradient></svg>`, absent: "href"},
		{name: "kelvin color", src: open + "<rect fill=\"blac\u212A\" width=\"1\" height=\"1\"/></svg>", absent: "\u212A"},
		{name: "kelvin pink", src: open + "<rect fill=\"pin\u212A\" stroke=\"dar\u212Ablue\" width=\"1\" height=\"1\"/></svg>", absent: "\u212A"},
		{name: "kelvin khaki", src: open + "<linearGradient><stop stop-color=\"\u212Ahaki\"/></linearGradient>" + rect + "</svg>", absent: "\u212A"},
		{name: "dotted i color", src: open + "<rect fill=\"p\u0130nk\" stroke=\"l\u0130me\" width=\"1\" height=\"1\"/></svg>", absent: "\u0130"},
		{name: "kelvin color reference", src: open + `<rect fill="blac&#x212A;" width="1" height="1"/></svg>`, absent: "\u212A"},
		{name: "dotted i reference", src: open + `<rect fill="p&#x130;nk" width="1" height="1"/></svg>`, absent: "\u0130"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, _, err := Sanitize([]byte(tc.src), Limits{})
			if tc.reject {
				if err == nil {
					t.Fatalf("Sanitize accepted %q", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("Sanitize = %v", err)
			}
			if err := validateOutput(out); err != nil {
				t.Fatalf("output: %v\n%s", err, out)
			}
			if tc.absent != "" && strings.Contains(string(out), tc.absent) {
				t.Fatalf("output still contains %q\n%s", tc.absent, out)
			}
			if tc.limitNeedle != "" && strings.Count(string(out), tc.limitNeedle) > tc.limitCount {
				t.Fatalf("count of %q exceeds %d\n%s", tc.limitNeedle, tc.limitCount, out)
			}
		})
	}
}

func TestForbiddenMarkupStructure(t *testing.T) {
	t.Parallel()
	const decl = `<?xml version="1.0" encoding="UTF-8"?>`
	const open = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1">`
	good := decl + open + `<rect fill="style" width="1" height="1"/></svg>`
	if err := forbiddenMarkup([]byte(good)); err != nil {
		t.Fatalf("false positive: %v", err)
	}
	for _, bad := range []string{
		`<rect href="javascript:alert(1)" width="1" height="1"/>`,
		`<rect style="fill:red" width="1" height="1"/>`,
		`<rect onclick="alert(1)" width="1" height="1"/>`,
		`<rect fill="http://evil.example/a" width="1" height="1"/>`,
		`<rect fill="https://evil.example/a" width="1" height="1"/>`,
		`<rect fill="data:text/plain,x" width="1" height="1"/>`,
		`<rect fill="javascript:alert(1)" width="1" height="1"/>`,
		`<rect fill="HTTP://evil.example/a" width="1" height="1"/>`,
		`<rect fill="JavaScript:alert(1)" width="1" height="1"/>`,
		"<rect fill=\"blac\u212A\" width=\"1\" height=\"1\"/>",
		`<rect HREF="https://evil.example/a" width="1" height="1"/>`,
	} {
		doc := decl + open + bad + "</svg>"
		if err := forbiddenMarkup([]byte(doc)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestOutputTokenInvariants(t *testing.T) {
	t.Parallel()
	const decl = `<?xml version="1.0" encoding="UTF-8"?>`
	const open = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1">`
	good, _, err := Sanitize([]byte(open+`<rect width="1" height="1"/></svg>`), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := validateOutput(good); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, src string }{
		{name: "text", src: decl + open + `<rect width="1" height="1"/>text</svg>`},
		{name: "comment", src: decl + open + `<!-- hi --><rect width="1" height="1"/></svg>`},
		{name: "directive", src: `<!DOCTYPE svg>` + decl + open + `<rect width="1" height="1"/></svg>`},
		{name: "processing instruction", src: decl + open + `<?xml-stylesheet type="text/xsl" href="a"?><rect width="1" height="1"/></svg>`},
		{name: "nested clip reference", src: decl + open + `<clipPath id="atlas-svg-1"><rect clip-path="url(#atlas-svg-1)" width="1" height="1"/></clipPath><rect width="1" height="1"/></svg>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := validateOutput([]byte(tc.src)); err == nil {
				t.Fatal("accepted disallowed output")
			}
		})
	}
	if strings.Contains(string(good), "<!--") {
		t.Fatalf("sanitized output contains a comment: %s", good)
	}
}
