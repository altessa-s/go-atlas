// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun

import (
	"cmp"
	"slices"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"cel.dev/cel-go/common"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/runes"
	"cel.dev/cel-go/common/types"
)

// Span identifies a half-open source fragment in UTF-16 code units.
// Start and End are zero-based offsets, and Line and Column are one-based.
type Span struct{ Start, End, Line, Column int }

// Issue is a syntax, type checking, or validation diagnostic.
type Issue struct {
	Message string
	Span    Span
}

// Literal is a decoded CEL string with the span of its source token.
type Literal struct {
	Value string
	Span  Span
}

type sourcePoint struct {
	byteOffset int
	utf16      int
}

type sourceSpans struct {
	source common.Source
	text   string
	points []sourcePoint
}

func checkSourceSize(text string, limit int) *Issue {
	if len(text) <= limit {
		return nil
	}
	count := 0
	for range text {
		count++
		if count > limit {
			err := runes.SizeLimitError{Size: count, Limit: limit}
			return &Issue{Message: err.Error(), Span: firstSpan(text)}
		}
	}
	return nil
}

func firstSpan(text string) Span {
	span := Span{Line: 1, Column: 1}
	if text != "" {
		r, _ := utf8.DecodeRuneInString(text)
		span.End = utf16.RuneLen(r)
	}
	return span
}

func (s *sourceSpans) index() []sourcePoint {
	if s.points == nil {
		s.points = make([]sourcePoint, 0, utf8.RuneCountInString(s.text)+1)
		units := 0
		for offset, r := range s.text {
			s.points = append(s.points, sourcePoint{byteOffset: offset, utf16: units})
			units += utf16.RuneLen(r)
		}
		s.points = append(s.points, sourcePoint{byteOffset: len(s.text), utf16: units})
	}
	return s.points
}

func (s *sourceSpans) rangeEnd(r ast.OffsetRange) int {
	points := s.index()
	start := min(max(int(r.Start), 0), len(points)-1)
	// cel-go's default parser uses a code-point start and adds the token's byte length to it.
	endByte := points[start].byteOffset + int(r.Stop-r.Start)
	return sort.Search(len(points), func(i int) bool { return points[i].byteOffset >= endByte })
}

func (s *sourceSpans) span(start, end int) Span {
	points := s.index()
	start = min(max(start, 0), len(points)-1)
	end = min(max(end, start), len(points)-1)
	lineOffsets := s.source.LineOffsets()
	line := sort.Search(len(lineOffsets), func(i int) bool { return lineOffsets[i] > int32(start) })
	lineStart := 0
	if line > 0 {
		lineStart = int(lineOffsets[line-1])
	}
	return Span{
		Start: points[start].utf16, End: points[end].utf16, Line: line + 1,
		Column: points[start].utf16 - points[lineStart].utf16 + 1,
	}
}

func (s *sourceSpans) issues(errs []*common.Error, info *ast.SourceInfo) []Issue {
	issues := make([]Issue, 0, len(errs))
	for _, err := range errs {
		span := firstSpan(s.text)
		if offset, ok := s.source.LocationOffset(err.Location); ok && offset >= 0 {
			start := int(offset)
			end := start + 1
			if r, found := info.GetOffsetRange(err.ExprID); found {
				if stop := s.rangeEnd(r); stop > start {
					end = stop
				}
			}
			span = s.span(start, end)
		}
		issues = append(issues, Issue{Message: issueMessage(err.Message), Span: span})
	}
	return issues
}

const maxIssueBytes = 512

func issueMessage(message string) string {
	if len(message) <= maxIssueBytes {
		return strings.ToValidUTF8(message, "?")
	}
	const marker = "..."
	end := maxIssueBytes - len(marker)
	for end > 0 && !utf8.RuneStart(message[end]) {
		end--
	}
	return strings.ToValidUTF8(message[:end], "?") + marker
}

func (s *sourceSpans) literals(tree *ast.AST) []Literal {
	var literals []Literal
	ast.PreOrderVisit(tree.Expr(), ast.NewExprVisitor(func(expr ast.Expr) {
		if expr.Kind() != ast.LiteralKind {
			return
		}
		value, ok := expr.AsLiteral().(types.String)
		r, found := tree.SourceInfo().GetOffsetRange(expr.ID())
		if ok && found {
			literals = append(literals, Literal{Value: string(value), Span: s.span(int(r.Start), s.rangeEnd(r))})
		}
	}))
	slices.SortFunc(literals, func(a, b Literal) int { return cmp.Compare(a.Span.Start, b.Span.Start) })
	return slices.Compact(literals)
}
