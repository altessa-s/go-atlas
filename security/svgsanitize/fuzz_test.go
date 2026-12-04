// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize

import (
	"bytes"
	"encoding/xml"
	"io"
	"math"
	"slices"
	"strconv"
	"testing"
)

func FuzzSanitize(f *testing.F) {
	const open = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1">`
	f.Add([]byte(open + `<rect fill="url(#g)" x=".1"/><linearGradient id="g"><stop offset="1e-1"/></linearGradient></svg>`))
	f.Add([]byte(open + `<path d="M0.2-2L5 4" transform="scale(.1) rotate(1,0,0)" opacity="12%"/></svg>`))
	f.Add([]byte(open + `<script><use href="#x"/></script><rect fill="url(https://example.com)"/></svg>`))
	f.Add([]byte(`<!DOCTYPE svg>` + open + `<rect/></svg>`))
	f.Fuzz(func(t *testing.T, src []byte) {
		out, _, err := Sanitize(src, Limits{})
		if err != nil {
			return
		}
		if err := Verify(out, Limits{}); err != nil {
			t.Fatalf("output is not a fixed point: %v", err)
		}
		checkOutput(t, out)
	})
}

func checkOutput(t *testing.T, out []byte) {
	t.Helper()
	decoder := xml.NewDecoder(bytes.NewReader(out))
	names := map[string]string{}
	type ref struct{ attr, id string }
	var refs []ref
	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		tag := start.Name.Local
		if start.Name.Space != svgNamespace || (!isShape(tag) && !slices.Contains(
			[]string{"svg", "g", "defs", "linearGradient", "radialGradient", "stop", "clipPath"}, tag)) {
			t.Fatalf("element %v", start.Name)
		}
		for _, a := range start.Attr {
			name, value := a.Name.Local, a.Value
			if tag == "svg" && a.Name == (xml.Name{Local: "xmlns"}) && value == svgNamespace {
				continue
			}
			if a.Name.Space != "" || !slices.Contains(attributeOrder[:], name) ||
				!keepAttribute(&node{name: tag}, name, value, tag == "svg", frame{}) {
				t.Fatalf("attribute %v=%q", a.Name, value)
			}
			if name == "id" {
				if _, found := names[value]; found {
					t.Fatalf("repeated ID %q", value)
				}
				names[value] = tag
				continue
			}
			if id := reference(value); id != "" {
				refs = append(refs, ref{name, id})
				continue
			}
			checkNumbers(t, name, value)
		}
	}
	for _, r := range refs {
		tag := names[r.id]
		if (r.attr == "clip-path" && tag != "clipPath") || (r.attr != "clip-path" && tag != "linearGradient" && tag != "radialGradient") {
			t.Fatalf("invalid reference %s to %q (%s)", r.attr, r.id, tag)
		}
	}
}

func checkNumbers(t *testing.T, name, value string) {
	t.Helper()
	switch name {
	case "d":
		// Arc flags can adjoin a coordinate. Use the path scanner to
		// separate those fields before checking each number.
		if _, ok := pathMetrics(value); !ok {
			t.Fatalf("invalid path %q", value)
		}
		return
	case "preserveAspectRatio":
		return
	case "fill", "stroke", "stop-color":
		if colorPattern.MatchString(value) {
			return
		}
	}
	for _, token := range numberToken.FindAllString(value, -1) {
		n, err := strconv.ParseFloat(token, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || math.Abs(n) > 1_000_000 || len(token) > 12 {
			t.Fatalf("invalid number %q in %s=%q", token, name, value)
		}
	}
}

func TestCycleGuard(t *testing.T) {
	t.Parallel()
	a, b := &node{name: "linearGradient"}, &node{name: "clipPath"}
	if got := checkCycles(map[*node][]*node{a: {b}, b: {a}}); got != ErrReferenceCycle {
		t.Fatalf("cycle = %v", got)
	}
}

func TestCompactArcArguments(t *testing.T) {
	t.Parallel()
	if count, valid := pathMetrics("M0 0A1 2 3 010.0000000001 5 1 2 3 014 5"); count != 3 || !valid {
		t.Fatalf("compact arcs = %d, %v", count, valid)
	}
}
