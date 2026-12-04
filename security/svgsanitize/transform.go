// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize

import (
	"math"
	"strings"
)

const (
	maxTransformFunctions = 16
	skewPeriodDegrees     = 180
	rightAngleDegrees     = 90
	matrixArgs            = 6
	pairArgs              = 2
	rotateArgs            = 3
)

// matrix is a 2D affine transform stored as [a c e; b d f; 0 0 1].
type matrix struct {
	a, b, c, d, e, f float64
}

func identityMatrix() matrix { return matrix{a: 1, d: 1} }

// mul returns m × n. Coordinates see n first, then m.
func (m matrix) mul(n matrix) matrix {
	return matrix{
		a: m.a*n.a + m.c*n.b,
		b: m.b*n.a + m.d*n.b,
		c: m.a*n.c + m.c*n.d,
		d: m.b*n.c + m.d*n.d,
		e: m.a*n.e + m.c*n.f + m.e,
		f: m.b*n.e + m.d*n.f + m.f,
	}
}

func (m matrix) bounded() bool {
	return finiteBound(m.a) && finiteBound(m.b) && finiteBound(m.c) &&
		finiteBound(m.d) && finiteBound(m.e) && finiteBound(m.f)
}

func finiteBound(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && math.Abs(v) <= maxNumberValue
}

func (f frame) coordinateTransform() matrix {
	if !f.hasCTM {
		return identityMatrix()
	}
	return f.ctm
}

// parseTransform reads one transform list. Functions apply from last to first,
// matching nested groups. Every partial product must stay inside the same
// coefficient ceiling as a literal number, which is below the overflow point
// of float32 and float64 renderers.
func parseTransform(value string) (matrix, bool) {
	if value == "" {
		return matrix{}, false
	}
	acc := identityMatrix()
	count := 0
	for {
		name, rest, ok := strings.Cut(value, "(")
		if !ok {
			return matrix{}, false
		}
		args, rest, ok := strings.Cut(rest, ")")
		if !ok {
			return matrix{}, false
		}
		count++
		if count > maxTransformFunctions {
			return matrix{}, false
		}
		values, ok := numberList(args)
		if !ok {
			return matrix{}, false
		}
		step, ok := transformStep(strings.Trim(name, xmlSpace), values)
		if !ok {
			return matrix{}, false
		}
		acc = acc.mul(step)
		if !acc.bounded() {
			return matrix{}, false
		}
		if strings.Trim(rest, xmlSpace) == "" {
			return acc, true
		}
		value, ok = afterSeparator(rest)
		if !ok {
			return matrix{}, false
		}
	}
}

func acceptTransform(value string, base matrix) bool {
	local, ok := parseTransform(value)
	if !ok {
		return false
	}
	return base.mul(local).bounded()
}

func transformStep(name string, v []float64) (matrix, bool) {
	switch name {
	case "matrix":
		if len(v) != matrixArgs {
			return matrix{}, false
		}
		return matrix{a: v[0], b: v[1], c: v[2], d: v[3], e: v[4], f: v[5]}, true
	case "translate":
		if len(v) != 1 && len(v) != pairArgs {
			return matrix{}, false
		}
		m := identityMatrix()
		m.e = v[0]
		if len(v) == pairArgs {
			m.f = v[1]
		}
		return m, true
	case "scale":
		if len(v) != 1 && len(v) != pairArgs {
			return matrix{}, false
		}
		sy := v[0]
		if len(v) == pairArgs {
			sy = v[1]
		}
		return matrix{a: v[0], d: sy}, true
	case "rotate":
		if len(v) != 1 && len(v) != rotateArgs {
			return matrix{}, false
		}
		return rotateMatrix(v), true
	case "skewX":
		return skewMatrix(v, true)
	case "skewY":
		return skewMatrix(v, false)
	default:
		return matrix{}, false
	}
}

func rotateMatrix(v []float64) matrix {
	// Sincos returns sine first.
	sin, cos := math.Sincos(degreesToRadians(v[0]))
	m := matrix{a: cos, b: sin, c: -sin, d: cos}
	if len(v) == rotateArgs {
		cx, cy := v[1], v[2]
		m.e = cx*(1-cos) + cy*sin
		m.f = cy*(1-cos) - cx*sin
	}
	return m
}

func skewMatrix(v []float64, horizontal bool) (matrix, bool) {
	if len(v) != 1 {
		return matrix{}, false
	}
	tangent, ok := skewTangent(v[0])
	if !ok {
		return matrix{}, false
	}
	if horizontal {
		return matrix{a: 1, c: tangent, d: 1}, true
	}
	return matrix{a: 1, b: tangent, d: 1}, true
}

func skewTangent(angle float64) (float64, bool) {
	reduced := math.Mod(math.Abs(angle), skewPeriodDegrees)
	if reduced == rightAngleDegrees {
		return 0, false
	}
	tangent := math.Tan(degreesToRadians(angle))
	if !finiteBound(tangent) {
		return 0, false
	}
	return tangent, true
}

func degreesToRadians(angle float64) float64 {
	return angle * math.Pi / skewPeriodDegrees
}
