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

func TestIdentifierRewrite(t *testing.T) {
	t.Parallel()
	raw := strings.Replace(svg(`<g id="group"><stop id="s"/><rect id="body" width="10" height="10"/></g>`), "<svg ", `<svg id="location" `, 1)
	got, _, err := svgsanitize.Sanitize([]byte(raw), svgsanitize.Limits{})
	if err != nil {
		t.Fatalf("Sanitize = %v", err)
	}
	if bytes.Contains(got, []byte("location")) || bytes.Contains(got, []byte("body")) || bytes.Contains(got, []byte("id=")) {
		t.Fatalf("attacker id survived: %s", got)
	}
	left := svg(`<defs><linearGradient id="location"/><clipPath id="body"><rect width="1" height="1"/></clipPath></defs><rect id="document" fill="url(#location)" clip-path="url(#body)" width="1" height="1"/>`)
	right := svg(`<defs><linearGradient id="aaaa"/><clipPath id="bbbb"><rect width="1" height="1"/></clipPath></defs><rect id="cccc" fill="url(#aaaa)" clip-path="url(#bbbb)" width="1" height="1"/>`)
	a, _, err := svgsanitize.Sanitize([]byte(left), svgsanitize.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := svgsanitize.Sanitize([]byte(right), svgsanitize.Limits{})
	if err != nil || !bytes.Equal(a, b) {
		t.Fatalf("rewrite is not deterministic\n%s\n%s\n%v", a, b, err)
	}
	want := `<linearGradient id="atlas-svg-1"/><clipPath id="atlas-svg-2"><rect width="1" height="1"/></clipPath>`
	if !bytes.Contains(a, []byte(want)) || !bytes.Contains(a, []byte(`fill="url(#atlas-svg-1)"`)) || !bytes.Contains(a, []byte(`clip-path="url(#atlas-svg-2)"`)) {
		t.Fatalf("Sanitize = %s", a)
	}
	for _, leaked := range []string{"location", "body", "document", "aaaa", "bbbb", "cccc"} {
		if bytes.Contains(a, []byte(leaked)) {
			t.Fatalf("leaked %s in %s", leaked, a)
		}
	}
}
