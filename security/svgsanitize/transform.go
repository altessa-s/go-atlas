// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize

import (
	"math"
	"slices"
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

// transformValue is a matrix plus two budgets that a zero or tiny scale cannot
// reset. amp bounds linear expansion. translation bounds translation length
// after that expansion has magnified it.
type transformValue struct {
	matrix      matrix
	amp         float64
	translation float64
}

func (f frame) inherited() transformValue {
	if !f.hasCTM {
		return transformValue{matrix: identityMatrix(), amp: 1}
	}
	amp := f.amp
	if amp < 1 {
		amp = 1
	}
	return transformValue{matrix: f.ctm, amp: amp, translation: f.translation}
}

// compose applies local after v. Amplification multiplies and never shrinks.
// Translation length accumulates after magnification by the amplification seen
// so far, so a leading zero scale cannot hide a later offset or expansion.
func (v transformValue) compose(local transformValue) (transformValue, bool) {
	baseAmp, ok := normalizeAmp(v.amp)
	if !ok {
		return transformValue{}, false
	}
	localAmp, ok := normalizeAmp(local.amp)
	if !ok {
		return transformValue{}, false
	}
	amp := baseAmp * localAmp
	translation := v.translation + baseAmp*local.translation
	product := v.matrix.mul(local.matrix)
	if !product.bounded() || !finiteBudget(amp, translation) {
		return transformValue{}, false
	}
	return transformValue{matrix: product, amp: amp, translation: translation}, true
}

func normalizeAmp(v float64) (float64, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	if v < 1 {
		return 1, true
	}
	return v, true
}

func finiteBudget(amp, translation float64) bool {
	return !math.IsNaN(amp) && !math.IsNaN(translation) && !math.IsInf(amp, 0) && !math.IsInf(translation, 0) &&
		amp <= maxNumberValue && translation >= 0 && translation <= maxNumberValue
}

// parseTransform reads one transform list. Functions apply from last to first,
// matching nested groups. Every prefix and suffix product must stay inside the
// same coefficient ceiling as a literal number, and the monotonic amplification
// and translation budgets must stay inside that ceiling too.
func parseTransform(value string) (transformValue, bool) {
	steps, ok := transformSteps(value)
	if !ok {
		return transformValue{}, false
	}
	folded, ok := foldTransform(steps)
	if !ok || !suffixesBounded(steps) {
		return transformValue{}, false
	}
	return folded, true
}

func transformSteps(value string) ([]matrix, bool) {
	if value == "" {
		return nil, false
	}
	steps := make([]matrix, 0, maxTransformFunctions)
	for {
		name, rest, found := strings.Cut(value, "(")
		if !found {
			return nil, false
		}
		args, rest, found := strings.Cut(rest, ")")
		if !found {
			return nil, false
		}
		if len(steps) == maxTransformFunctions {
			return nil, false
		}
		values, ok := numberList(args)
		if !ok {
			return nil, false
		}
		step, ok := transformStep(strings.Trim(name, xmlSpace), values)
		if !ok {
			return nil, false
		}
		steps = append(steps, step)
		if strings.Trim(rest, xmlSpace) == "" {
			return steps, true
		}
		value, ok = afterSeparator(rest)
		if !ok {
			return nil, false
		}
	}
}

func foldTransform(steps []matrix) (transformValue, bool) {
	current := transformValue{matrix: identityMatrix(), amp: 1}
	for _, step := range steps {
		next, ok := current.compose(transformValue{
			matrix:      step,
			amp:         linearFactor(step),
			translation: math.Hypot(step.e, step.f),
		})
		if !ok {
			return transformValue{}, false
		}
		current = next
	}
	return current, true
}

// suffixesBounded rejects a leading zero or tiny scale that hides a large
// product of the functions a renderer applies first.
func suffixesBounded(steps []matrix) bool {
	acc := identityMatrix()
	for _, step := range slices.Backward(steps) {
		acc = step.mul(acc)
		if !acc.bounded() {
			return false
		}
	}
	return true
}

// linearFactor is at least 1, so a shrinking scale cannot reduce the running
// amplification. It is an upper bound on the linear map, capped at the
// coefficient ceiling when the function's own entries already sit on it.
func linearFactor(m matrix) float64 {
	peak := maxAbs(m.a, m.b, m.c, m.d)
	bound := operatorBound(m)
	if math.IsNaN(bound) || math.IsInf(bound, 0) {
		return math.Inf(1)
	}
	if bound > maxNumberValue && peak <= maxNumberValue {
		bound = maxNumberValue
	}
	if bound < peak {
		bound = peak
	}
	if bound < 1 {
		return 1
	}
	return bound
}

func operatorBound(m matrix) float64 {
	row := math.Max(math.Abs(m.a)+math.Abs(m.c), math.Abs(m.b)+math.Abs(m.d))
	col := math.Max(math.Abs(m.a)+math.Abs(m.b), math.Abs(m.c)+math.Abs(m.d))
	return math.Sqrt(row * col)
}

func maxAbs(values ...float64) float64 {
	var peak float64
	for _, v := range values {
		if a := math.Abs(v); a > peak {
			peak = a
		}
	}
	return peak
}

func acceptTransform(value string, base transformValue) bool {
	local, ok := parseTransform(value)
	if !ok {
		return false
	}
	_, ok = base.compose(local)
	return ok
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
