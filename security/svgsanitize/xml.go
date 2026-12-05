// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize

import (
	"bytes"
	"encoding/xml"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	xmlPrefix      = "xml"
	xmlnsPrefix    = "xmlns"
	dimensions     = 2
	xmlNamespace   = "http://www.w3.org/XML/1998/namespace"
	xmlnsNamespace = "http://www.w3.org/2000/xmlns/"
	xmlSpace       = " \t\n\r"
)

// Match declaration fields in XML order and require matching quotation marks.
var declaration = regexp.MustCompile(
	`^[ \t\r\n]*version[ \t\r\n]*=[ \t\r\n]*("1\.0"|'1\.0')` +
		`([ \t\r\n]+encoding[ \t\r\n]*=[ \t\r\n]*("(?:[Uu][Tt][Ff]-8)"|'(?:[Uu][Tt][Ff]-8)'))?` +
		`([ \t\r\n]+standalone[ \t\r\n]*=[ \t\r\n]*("(yes|no)"|'(yes|no)'))?[ \t\r\n]*$`)

type frame struct {
	name                 xml.Name
	kept                 *node
	namespaces           []binding
	gradientStops        *int
	inClip, inDefinition bool
	// ctm is the transform inherited from ancestors. hasCTM distinguishes an
	// explicit matrix, including scale(0), from the zero frame value.
	// amp and translation are non-decreasing budgets. A zero or tiny scale
	// does not reset them.
	ctm         matrix
	hasCTM      bool
	amp         float64
	translation float64
}

type binding struct {
	prefix, previous string
	hadPrevious      bool
}

func (d *document) parse(src []byte) error {
	dec := xml.NewDecoder(bytes.NewReader(src))
	dec.Strict = true
	namespaces := map[string]string{xmlPrefix: xmlNamespace}
	frames := make([]frame, 0, maxDepth)
	for {
		start := dec.InputOffset()
		token, err := dec.RawToken()
		if err == io.EOF {
			if d.root == nil || len(frames) != 0 {
				return ErrMalformed
			}
			return nil
		}
		if err != nil {
			return ErrMalformed
		}
		switch t := token.(type) {
		case xml.StartElement:
			raw := src[start:dec.InputOffset()]
			if !separatedAttributes(raw) || !validCharacterReferences(raw) {
				return ErrMalformed
			}
			if err := d.start(t, &frames, namespaces); err != nil {
				return err
			}
		case xml.EndElement:
			if len(frames) == 0 || frames[len(frames)-1].name != t.Name {
				return ErrMalformed
			}
			frames[len(frames)-1].restoreNamespaces(namespaces)
			frames = frames[:len(frames)-1]
		default:
			if err := checkOtherToken(t, src[start:dec.InputOffset()], start == 0, len(frames) == 0); err != nil {
				return err
			}
		}
	}
}

func checkOtherToken(token xml.Token, raw []byte, first, outsideRoot bool) error {
	switch t := token.(type) {
	case xml.Directive:
		return ErrDirective
	case xml.ProcInst:
		if t.Target != xmlPrefix || !first || !declaration.Match(t.Inst) {
			return ErrDirective
		}
	case xml.CharData:
		if outsideRoot && len(bytes.Trim(raw, xmlSpace)) != 0 {
			return ErrMalformed
		}
		if !bytes.HasPrefix(raw, []byte("<![CDATA[")) && !validCharacterReferences(raw) {
			return ErrMalformed
		}
	case xml.Comment:
		if bytes.HasSuffix(t, []byte("-")) {
			return ErrMalformed
		}
	}
	return nil
}

// encoding/xml can replace a surrogate reference with U+FFFD. Check the raw
// token so the replacement cannot hide an invalid XML character.
func validCharacterReferences(src []byte) bool {
	for {
		_, rest, found := bytes.Cut(src, []byte("&#"))
		if !found {
			return true
		}
		digits, rest, terminated := bytes.Cut(rest, []byte(";"))
		base := 10
		if hex, ok := bytes.CutPrefix(digits, []byte("x")); ok {
			digits, base = hex, 16
		}
		code, err := strconv.ParseUint(string(digits), base, 32)
		if !terminated || err != nil || code > utf8.MaxRune || !validXMLCharacter(rune(code)) {
			return false
		}
		src = rest
	}
}

// The XML decoder accepts consecutive attributes with no intervening space.
func separatedAttributes(src []byte) bool {
	for {
		start := bytes.IndexAny(src, `"'`)
		if start < 0 {
			return true
		}
		end := bytes.IndexByte(src[start+1:], src[start])
		if end < 0 {
			return false
		}
		src = src[start+end+2:]
		if len(src) == 0 || !strings.ContainsRune(xmlSpace+"/>", rune(src[0])) {
			return false
		}
	}
}

func (f *frame) restoreNamespaces(namespaces map[string]string) {
	for _, binding := range f.namespaces {
		if binding.hadPrevious {
			namespaces[binding.prefix] = binding.previous
		} else {
			delete(namespaces, binding.prefix)
		}
	}
}

func (d *document) start(start xml.StartElement, frames *[]frame, namespaces map[string]string) error {
	depth := len(*frames)
	if depth == maxDepth {
		return ErrDepth
	}
	d.elements++
	if d.elements > d.limits.MaxElements {
		return ErrElements
	}
	if depth == 0 && d.root != nil {
		return ErrMalformed
	}
	next := frame{name: start.Name}
	attrs, err := next.resolve(start.Attr, namespaces)
	if err != nil {
		return err
	}
	name, ok := resolveName(start.Name, namespaces, true)
	if !ok {
		return ErrMalformed
	}
	if depth == 0 && (name.Space != svgNamespace || name.Local != "svg") {
		return ErrRoot
	}
	var parent frame
	if depth > 0 {
		parent = (*frames)[depth-1]
	}
	next.inClip = parent.inClip || name == svgName(tagClipPath)
	next.inDefinition = parent.inDefinition || next.inClip ||
		name == svgName("defs") || name == svgName(tagStop) || (name.Space == svgNamespace && isGradient(name.Local))
	next.gradientStops = parent.gradientStops
	if depth == 0 {
		next.ctm = identityMatrix()
		next.hasCTM = true
		next.amp = 1
	} else {
		next.ctm = parent.ctm
		next.hasCTM = parent.hasCTM
		next.amp = parent.amp
		next.translation = parent.translation
	}
	if err := d.countGeometry(name, attrs, &next); err != nil {
		return err
	}
	if depth == 0 || canKeep(parent, name) {
		next.kept = d.keep(name.Local, attrs, depth == 0, next)
		if local, ok := parseTransform(next.kept.attrs[attrTransform]); ok {
			if composed, ok := next.inherited().compose(local); ok {
				next.ctm = composed.matrix
				next.hasCTM = true
				next.amp = composed.amp
				next.translation = composed.translation
			}
		}
		if depth == 0 {
			d.root = next.kept
		} else {
			parent.kept.children = append(parent.kept.children, next.kept)
		}
	} else {
		d.report.RemovedElements++
		d.report.RemovedAttributes += len(attrs)
	}
	*frames = append(*frames, next)
	return nil
}

func svgName(local string) xml.Name { return xml.Name{Space: svgNamespace, Local: local} }

func (f *frame) resolve(attrs []xml.Attr, namespaces map[string]string) ([]xml.Attr, error) {
	seen := make(map[xml.Name]struct{}, len(attrs))
	remaining := make([]xml.Attr, 0, len(attrs))
	for _, attr := range attrs {
		if len(attr.Value) > maxAttributeBytes {
			return nil, ErrAttributeTooLarge
		}
		if _, duplicate := seen[attr.Name]; duplicate {
			return nil, ErrMalformed
		}
		seen[attr.Name] = struct{}{}
		if attr.Name.Space == xmlnsPrefix || attr.Name == (xml.Name{Local: xmlnsPrefix}) {
			prefix := attr.Name.Local
			if attr.Name.Space == "" {
				prefix = ""
			}
			if !validBinding(prefix, attr.Value) {
				return nil, ErrMalformed
			}
			prev, ok := namespaces[prefix]
			f.namespaces = append(f.namespaces, binding{prefix, prev, ok})
			namespaces[prefix] = attr.Value
		} else {
			remaining = append(remaining, attr)
		}
	}
	clear(seen)
	for i, attr := range remaining {
		name, ok := resolveName(attr.Name, namespaces, false)
		if !ok {
			return nil, ErrMalformed
		}
		if _, duplicate := seen[name]; duplicate {
			return nil, ErrMalformed
		}
		seen[name] = struct{}{}
		remaining[i].Name = name
	}
	return remaining, nil
}

func validBinding(prefix, uri string) bool {
	return (prefix == "" || localStart.MatchString(prefix)) && !strings.Contains(prefix, ":") && prefix != xmlnsPrefix && uri != xmlnsNamespace &&
		(prefix == xmlPrefix) == (uri == xmlNamespace) && (prefix == "" || uri != "")
}

func resolveName(name xml.Name, namespaces map[string]string, element bool) (xml.Name, bool) {
	if strings.Contains(name.Local, ":") || (name.Space != "" && !localStart.MatchString(name.Local)) {
		return xml.Name{}, false
	}
	if name.Space == "" {
		if element {
			name.Space = namespaces[""]
		}
		return name, true
	}
	uri, ok := namespaces[name.Space]
	name.Space = uri
	return name, ok
}

// A local name following a prefix must start with an XML name-start rune.
var localStart = regexp.MustCompile(
	`^[A-Z_a-z\x{C0}-\x{D6}\x{D8}-\x{F6}\x{F8}-\x{2FF}\x{370}-\x{37D}\x{37F}-\x{1FFF}\x{200C}-\x{200D}` +
		`\x{2070}-\x{218F}\x{2C00}-\x{2FEF}\x{3001}-\x{D7FF}\x{F900}-\x{FDCF}\x{FDF0}-\x{FFFD}\x{10000}-\x{EFFFF}]`)

func canKeep(parent frame, name xml.Name) bool {
	if parent.kept == nil || name.Space != svgNamespace {
		return false
	}
	if parent.inClip {
		return parent.kept.name == tagClipPath && isShape(name.Local)
	}
	switch name.Local {
	case "g", "defs", "linearGradient", "radialGradient", tagStop, tagClipPath:
		return true
	default:
		return isShape(name.Local)
	}
}

func isShape(name string) bool {
	switch name {
	case "path", "rect", "circle", "ellipse", "line", "polyline", "polygon":
		return true
	default:
		return false
	}
}

func isGradient(name string) bool { return name == "linearGradient" || name == "radialGradient" }

func (d *document) countGeometry(name xml.Name, attrs []xml.Attr, next *frame) error {
	if name.Space == svgNamespace {
		switch {
		case isGradient(name.Local):
			d.gradients++
			if d.gradients > maxGradients {
				return ErrGradients
			}
			next.gradientStops = new(int)
		case name.Local == tagStop && next.gradientStops != nil:
			(*next.gradientStops)++
			if *next.gradientStops > maxStops {
				return ErrStops
			}
		case name.Local == tagClipPath:
			d.clipPaths++
			if d.clipPaths > maxClipPaths {
				return ErrClipPaths
			}
		}
	}
	for _, attr := range attrs {
		if attr.Name.Space != "" {
			continue
		}
		switch attr.Name.Local {
		case "d":
			d.geometryBytes += len(attr.Value)
			items, _ := pathMetrics(attr.Value)
			d.geometryItems += items
		case attrPoints:
			d.geometryBytes += len(attr.Value)
			d.geometryItems += (len(numberToken.FindAllStringIndex(attr.Value, -1)) + dimensions - 1) / dimensions
		}
		if d.geometryBytes > maxGeometryBytes || d.geometryItems > maxGeometryItems {
			return ErrGeometry
		}
	}
	return nil
}
