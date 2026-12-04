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
	const rect = `<rect width="1" height="1"/>`
	for _, tc := range []struct {
		name, src string
		reject    bool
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
		})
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
