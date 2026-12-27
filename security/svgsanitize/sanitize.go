// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"unicode/utf8"
)

const (
	// DefaultMaxBytes limits the source and serialized output by default.
	DefaultMaxBytes = 512 << 10
	// DefaultMaxElements is also the hard ceiling on total elements.
	DefaultMaxElements = 5000
	maxDepth           = 32
	maxAttributeBytes  = 64 << 10
	maxGeometryBytes   = 256 << 10
	maxGeometryItems   = 20000
	maxGradients       = 64
	maxStops           = 32
	maxClipPaths       = 64
	svgNamespace       = "http://www.w3.org/2000/svg"
	xmlDeclaration     = `<?xml version="1.0" encoding="UTF-8"?>`
)

var (
	// ErrInvalidLimits means a byte or element limit is negative.
	ErrInvalidLimits = errors.New("svgsanitize: invalid limits")
	// ErrTooLarge means the source or result exceeds the byte limit.
	ErrTooLarge = errors.New("svgsanitize: document exceeds byte limit")
	// ErrMalformed means the input is not well-formed UTF-8 XML 1.0.
	ErrMalformed = errors.New("svgsanitize: malformed XML")
	// ErrDirective means a directive or a processing instruction is disallowed.
	ErrDirective = errors.New("svgsanitize: disallowed XML directive or processing instruction")
	// ErrRoot means the root is not an SVG element in the SVG namespace.
	ErrRoot = errors.New("svgsanitize: invalid SVG root")
	// ErrViewBox means the root is missing a valid viewBox.
	ErrViewBox = errors.New("svgsanitize: invalid viewBox")
	// ErrElements means the document exceeds the element limit.
	ErrElements = errors.New("svgsanitize: too many elements")
	// ErrDepth means the document exceeds the depth limit.
	ErrDepth = errors.New("svgsanitize: document nested too deeply")
	// ErrAttributeTooLarge means an attribute value exceeds the size limit.
	ErrAttributeTooLarge = errors.New("svgsanitize: attribute value too large")
	// ErrGeometry means the document exceeds a path or polygon budget.
	ErrGeometry = errors.New("svgsanitize: geometry budget exceeded")
	// ErrGradients means the document contains too many gradients.
	ErrGradients = errors.New("svgsanitize: too many gradients")
	// ErrStops means a gradient contains too many stops.
	ErrStops = errors.New("svgsanitize: too many gradient stops")
	// ErrClipPaths means the document contains too many clip paths.
	ErrClipPaths = errors.New("svgsanitize: too many clip paths")
	// ErrNoDrawable means no drawable shape survives filtering.
	ErrNoDrawable = errors.New("svgsanitize: no drawable shape")
	// ErrReferenceCycle means the filtered elements form a reference cycle.
	ErrReferenceCycle = errors.New("svgsanitize: reference cycle")
	// ErrNotCanonical means the document differs from its sanitized serialization.
	ErrNotCanonical = errors.New("svgsanitize: noncanonical SVG")
)

// Limits controls document size. Zero fields use their defaults.
type Limits struct {
	MaxBytes int
	// MaxElements may lower the hard element ceiling.
	MaxElements int
}

// Report counts removed elements and attributes, including those in removed
// subtrees. Namespace declarations are serialization syntax and are excluded.
type Report struct {
	RemovedElements   int
	RemovedAttributes int
}

type node struct {
	name     string
	attrs    map[string]string
	children []*node
}

type document struct {
	limits                                                       Limits
	report                                                       Report
	root                                                         *node
	ids                                                          map[string]*node
	drawable                                                     bool
	elements, geometryBytes, geometryItems, gradients, clipPaths int
}

// Sanitize filters src and returns a canonical SVG and removal counts.
// On rejection, it returns no document and a zero report.
func Sanitize(src []byte, limits Limits) ([]byte, Report, error) {
	if limits.MaxBytes < 0 || limits.MaxElements < 0 {
		return nil, Report{}, ErrInvalidLimits
	}
	if limits.MaxBytes == 0 {
		limits.MaxBytes = DefaultMaxBytes
	}
	if limits.MaxElements == 0 || limits.MaxElements > DefaultMaxElements {
		limits.MaxElements = DefaultMaxElements
	}
	if len(src) > limits.MaxBytes {
		return nil, Report{}, ErrTooLarge
	}
	if !utf8.Valid(src) || !validXMLCharacters(src) {
		return nil, Report{}, ErrMalformed
	}
	d := document{limits: limits, ids: make(map[string]*node)}
	if err := d.parse(bytes.TrimPrefix(src, []byte("\xef\xbb\xbf"))); err != nil {
		return nil, Report{}, err
	}
	if d.root.attrs["viewBox"] == "" {
		return nil, Report{}, ErrViewBox
	}
	if !d.drawable {
		return nil, Report{}, ErrNoDrawable
	}
	if err := d.resolveReferences(); err != nil {
		return nil, Report{}, err
	}
	d.rewriteIDs()
	var out bytes.Buffer
	out.WriteString(xmlDeclaration)
	if err := d.root.write(&out, limits.MaxBytes, true); err != nil {
		return nil, Report{}, err
	}
	return out.Bytes(), d.report, nil
}

// Verify accepts only SVG that is byte-for-byte identical after sanitization.
func Verify(src []byte, limits Limits) error {
	out, _, err := Sanitize(src, limits)
	if err != nil {
		return err
	}
	if !bytes.Equal(src, out) {
		return ErrNotCanonical
	}
	return nil
}

func validXMLCharacters(src []byte) bool {
	for _, r := range string(src) {
		if !validXMLCharacter(r) {
			return false
		}
	}
	return true
}

func validXMLCharacter(r rune) bool {
	return (r >= ' ' || r == '\t' || r == '\n' || r == '\r') && r != '\ufffe' && r != '\uffff' && utf8.ValidRune(r)
}

func (n *node) write(out *bytes.Buffer, limit int, root bool) error {
	out.WriteByte('<')
	out.WriteString(n.name)
	if root {
		fmt.Fprintf(out, ` xmlns="%s"`, svgNamespace)
	}
	for _, name := range attributeOrder {
		if value, ok := n.attrs[name]; ok {
			fmt.Fprintf(out, ` %s="`, name)
			if err := xml.EscapeText(out, []byte(value)); err != nil {
				return err
			}
			out.WriteByte('"')
		}
	}
	if len(n.children) == 0 {
		out.WriteString("/>")
	} else {
		out.WriteByte('>')
		if out.Len() > limit {
			return ErrTooLarge
		}
		for _, child := range n.children {
			if err := child.write(out, limit, false); err != nil {
				return err
			}
		}
		fmt.Fprintf(out, "</%s>", n.name)
	}
	if out.Len() > limit {
		return ErrTooLarge
	}
	return nil
}
