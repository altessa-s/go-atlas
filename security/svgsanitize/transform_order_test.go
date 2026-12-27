// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize

import (
	"math"
	"testing"
)

func TestTransformApplyOrder(t *testing.T) {
	t.Parallel()
	got, ok := parseTransform("translate(10) scale(2)")
	m := got.matrix
	if !ok || m.a != 2 || m.d != 2 || m.e != 10 || m.b != 0 || m.c != 0 || m.f != 0 {
		t.Fatalf("translate then scale = %+v, %v", got, ok)
	}
	got, ok = parseTransform("scale(2) translate(10)")
	m = got.matrix
	if !ok || m.a != 2 || m.d != 2 || m.e != 20 {
		t.Fatalf("scale then translate = %+v, %v", got, ok)
	}
	got, ok = parseTransform("skewX(45)")
	m = got.matrix
	if !ok || m.a != 1 || math.Abs(m.c-1) > 1e-12 || m.d != 1 || m.b != 0 {
		t.Fatalf("skewX(45) = %+v, %v", got, ok)
	}
	if _, ok = parseTransform("skewY(90)"); ok {
		t.Fatal("accepted singular skewY")
	}
	if _, ok = parseTransform("scale(2,3,4)"); ok {
		t.Fatal("accepted scale with three arguments")
	}
	if _, ok = parseTransform("rotate(1,2)"); ok {
		t.Fatal("accepted rotate with two arguments")
	}
	if _, ok = parseTransform("matrix(1 0 0 1 0)"); ok {
		t.Fatal("accepted short matrix")
	}
	if _, ok = parseTransform("translate(1,2,3)"); ok {
		t.Fatal("accepted translate with three arguments")
	}
}
