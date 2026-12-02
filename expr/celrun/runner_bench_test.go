// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package celrun_test

import (
	"testing"

	"github.com/altessa-s/go-atlas/expr/celrun"
)

const benchmarkExpression = `score >= 50 && ['go', 'cel'].exists(tag, text.contains(tag))`

func BenchmarkCheck(b *testing.B) {
	runner := newRunner(b)
	variables := []celrun.Variable{{Name: "score", Type: "int"}, {Name: "text", Type: "string"}}
	check(b, runner, benchmarkExpression, variables...)
	for b.Loop() {
		check(b, runner, benchmarkExpression, variables...)
	}
}

func BenchmarkEval(b *testing.B) {
	program := check(b, newRunner(b), benchmarkExpression,
		celrun.Variable{Name: "score", Type: "int"}, celrun.Variable{Name: "text", Type: "string"}).Program
	values := map[string]any{"score": int64(65), "text": "go and cel"}
	ctx := b.Context()
	for b.Loop() {
		if _, err := program.Eval(ctx, values); err != nil {
			b.Fatal(err)
		}
	}
}
