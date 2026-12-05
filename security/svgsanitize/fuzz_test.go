// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzSanitize(f *testing.F) {
	const open = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1">`
	f.Add([]byte(open + `<rect fill="url(#g)" x=".1"/><linearGradient id="g"><stop offset="1e-1"/></linearGradient></svg>`))
	f.Add([]byte(open + `<path d="M0.2-2L5 4" transform="scale(.1) rotate(1,0,0)" opacity="12%"/></svg>`))
	f.Add([]byte(open + `<script><use href="#x"/></script><rect fill="url(https://example.com)"/></svg>`))
	f.Add([]byte(`<!DOCTYPE svg>` + open + `<rect/></svg>`))
	f.Add([]byte(open + `<a href="javascript:alert(1)"><rect width="1" height="1"/></a></svg>`))
	f.Add([]byte(open + `<animate attributeName="x" to="1"/><set attributeName="href"/><animateTransform attributeName="transform"/><rect width="1" height="1"/></svg>`))
	f.Add([]byte(open + `<image href="data:image/svg+xml;base64,PHN2Zy8+"/><feImage href="https://evil.example/a"/><rect width="1" height="1"/></svg>`))
	f.Add([]byte(open + `<filter><feImage/></filter><switch><rect width="1" height="1"/></switch><rect width="1" height="1"/></svg>`))
	f.Add([]byte(open + `<rect width="1" height="1" transform="` + strings.Repeat("scale(1000000) ", 8) + `"/></svg>`))
	f.Add([]byte(open + `<path d="M0 0 Z 1 1 1"/><path d="M0 0 A1 2 3 2 1 4 5"/><rect width="1" height="1"/></svg>`))
	f.Add([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><g xmlns="http://www.w3.org/1999/xhtml"><rect onclick="alert(1)"/></g><rect width="1" height="1"/></svg>`))
	f.Add([]byte(open + `<style>@import "http://evil.example/a";</style><rect width="1" height="1"/></svg>`))
	f.Add([]byte(open + `<rect width="1" height="1" transform="scale(1e-37) ` + strings.Repeat("scale(1000000) ", 7) + `"/></svg>`))
	f.Add([]byte(open + `<g transform="scale(0)">` + strings.Repeat(`<g transform="scale(1000000)">`, 8) + `<rect width="1" height="1"/>` + strings.Repeat("</g>", 9) + `</svg>`))
	f.Add([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10000 10000"><rect stroke-width="10000%" width="1000000%" height="100%" fill="style"/></svg>`))
	f.Add([]byte(open + `<rect fill="http" stroke="href" width="1" height="1"/><linearGradient><stop stop-color="red"/></linearGradient></svg>`))
	f.Add([]byte(open + "<rect fill=\"blac\u212A\" stroke=\"pin\u212A\" width=\"1\" height=\"1\"/>" +
		"<linearGradient><stop stop-color=\"\u212Ahaki\"/></linearGradient></svg>"))
	f.Add([]byte(open + "<rect fill=\"p\u0130nk\" stroke=\"l\u0130me\" width=\"1\" height=\"1\"/></svg>"))
	f.Add([]byte(open + `<rect fill="blac&#x212A;" width="1" height="1" stroke-width="10PX" transform="SCALE(2)"/></svg>`))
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
	if err := validateOutput(out); err != nil {
		t.Fatal(err)
	}
}

type outputRef struct{ attr, id string }

type outputLevel struct {
	name        xml.Name
	inClip      bool
	ctm         matrix
	amp         float64
	translation float64
}

func (l outputLevel) budget() transformValue {
	amp := l.amp
	if amp < 1 {
		amp = 1
	}
	return transformValue{matrix: l.ctm, amp: amp, translation: l.translation}
}

func validateOutput(out []byte) error {
	if i := bytes.IndexFunc(out, func(r rune) bool { return r >= utf8.RuneSelf }); i >= 0 {
		return fmt.Errorf("non-ASCII output at byte %d", i)
	}
	if err := forbiddenMarkup(out); err != nil {
		return err
	}
	decoder := xml.NewDecoder(bytes.NewReader(out))
	names := map[string]string{}
	var refs []outputRef
	var stack []outputLevel
	declared := false
	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch token := tok.(type) {
		case xml.ProcInst:
			if declared || len(stack) != 0 || token.Target != xmlPrefix {
				return fmt.Errorf("disallowed processing instruction %q", token.Target)
			}
			declared = true
		case xml.StartElement:
			if !declared {
				return errors.New("svg element before xml declaration")
			}
			level, elementRefs, err := checkStart(token, stack, names)
			if err != nil {
				return err
			}
			refs = append(refs, elementRefs...)
			stack = append(stack, level)
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1].name != token.Name {
				return fmt.Errorf("unbalanced end element %v", token.Name)
			}
			stack = stack[:len(stack)-1]
		default:
			return fmt.Errorf("disallowed token %T", tok)
		}
	}
	if !declared || len(stack) != 0 {
		return errors.New("unbalanced svg document")
	}
	for _, r := range refs {
		tag := names[r.id]
		if (r.attr == attrClipPath && tag != tagClipPath) || (r.attr != attrClipPath && !isGradient(tag)) {
			return fmt.Errorf("invalid reference %s to %q (%s)", r.attr, r.id, tag)
		}
	}
	return nil
}

func checkStart(start xml.StartElement, stack []outputLevel, names map[string]string) (outputLevel, []outputRef, error) {
	tag := start.Name.Local
	if start.Name.Space != svgNamespace || (!isShape(tag) && !slices.Contains(
		[]string{"svg", "g", "defs", "linearGradient", "radialGradient", "stop", tagClipPath}, tag)) {
		return outputLevel{}, nil, fmt.Errorf("element %v", start.Name)
	}
	parent := outputLevel{ctm: identityMatrix(), amp: 1}
	if len(stack) > 0 {
		parent = stack[len(stack)-1]
	}
	inClip := parent.inClip || tag == tagClipPath
	local, hasLocal, err := elementTransform(start.Attr, parent.budget())
	if err != nil {
		return outputLevel{}, nil, err
	}
	element := frame{
		inClip: inClip, ctm: parent.ctm, hasCTM: true,
		amp: parent.amp, translation: parent.translation,
	}
	var refs []outputRef
	for _, a := range start.Attr {
		name, value := a.Name.Local, a.Value
		if tag == "svg" && a.Name == (xml.Name{Local: "xmlns"}) && value == svgNamespace {
			continue
		}
		attrFrame := element
		if name == attrGradientTransform && hasLocal {
			attrFrame.ctm = local.matrix
			attrFrame.amp = local.amp
			attrFrame.translation = local.translation
		}
		if err := checkAttribute(&node{name: tag}, name, value, tag == "svg", attrFrame, a); err != nil {
			return outputLevel{}, nil, err
		}
		if name == "id" {
			if _, found := names[value]; found {
				return outputLevel{}, nil, fmt.Errorf("repeated ID %q", value)
			}
			names[value] = tag
			continue
		}
		if id := reference(value); id != "" {
			refs = append(refs, outputRef{name, id})
			continue
		}
		if err := numberError(name, value); err != nil {
			return outputLevel{}, nil, err
		}
	}
	level := outputLevel{
		name: start.Name, inClip: inClip, ctm: parent.ctm,
		amp: parent.amp, translation: parent.translation,
	}
	if hasLocal {
		level.ctm = local.matrix
		level.amp = local.amp
		level.translation = local.translation
	}
	return level, refs, nil
}

func elementTransform(attrs []xml.Attr, parent transformValue) (transformValue, bool, error) {
	for _, a := range attrs {
		if a.Name.Space != "" || a.Name.Local != attrTransform {
			continue
		}
		local, ok := parseTransform(a.Value)
		if !ok {
			return transformValue{}, false, fmt.Errorf("transform %q", a.Value)
		}
		composed, ok := parent.compose(local)
		if !ok {
			return transformValue{}, false, fmt.Errorf("transform %q", a.Value)
		}
		return composed, true, nil
	}
	return transformValue{}, false, nil
}

func checkAttribute(n *node, name, value string, root bool, f frame, a xml.Attr) error {
	if a.Name.Space != "" || !slices.Contains(attributeOrder[:], name) || !keepAttribute(n, name, value, root, f) {
		return fmt.Errorf("attribute %v=%q", a.Name, value)
	}
	return nil
}

func forbiddenMarkup(out []byte) error {
	decoder := xml.NewDecoder(bytes.NewReader(out))
	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		for _, attr := range start.Attr {
			if err := forbiddenAttribute(attr); err != nil {
				return err
			}
		}
	}
}

func forbiddenAttribute(attr xml.Attr) error {
	name, ok := asciiLower(attr.Name.Local)
	if !ok || forbiddenAttributeName(name) {
		return fmt.Errorf("forbidden markup %q", attr.Name.Local)
	}
	if name == "xmlns" && attr.Name.Space == "" && attr.Value == svgNamespace {
		return nil
	}
	value, ok := asciiLower(attr.Value)
	if !ok {
		return fmt.Errorf("non-ASCII attribute value %q", attr.Name.Local)
	}
	for _, scheme := range [...]string{"javascript:", "data:", "https:", "http:"} {
		if strings.Contains(value, scheme) {
			return fmt.Errorf("forbidden markup %q", scheme)
		}
	}
	return nil
}

func forbiddenAttributeName(name string) bool {
	switch name {
	case "href", "style":
		return true
	case "opacity":
		return false
	default:
		return strings.HasPrefix(name, "on")
	}
}

func numberError(name, value string) error {
	switch name {
	case "d":
		// Arc flags can adjoin a coordinate. Use the path scanner to
		// separate those fields before checking each number.
		if _, ok := pathMetrics(value); !ok {
			return fmt.Errorf("invalid path %q", value)
		}
		return nil
	case "preserveAspectRatio":
		return nil
	case attrFill, attrStroke, "stop-color":
		if validColor(value) {
			return nil
		}
	}
	for _, token := range numberToken.FindAllString(value, -1) {
		n, err := strconv.ParseFloat(token, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || math.Abs(n) > maxNumberValue || len(token) > maxNumberChars {
			return fmt.Errorf("invalid number %q in %s=%q", token, name, value)
		}
	}
	return nil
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
