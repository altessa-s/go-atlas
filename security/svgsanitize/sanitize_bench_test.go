// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package svgsanitize_test

import (
	"testing"

	"github.com/altessa-s/go-atlas/security/svgsanitize"
)

func BenchmarkSanitize(b *testing.B) {
	src := []byte(svg(`<defs><linearGradient id="g"><stop offset="25%" stop-color="#acf"/></linearGradient></defs>
  <g transform="translate(0,1) scale(2)"><path d="M1,1 L9,2 L4,3 Z" fill="url(#g)" stroke="black"/></g>`))
	b.ReportAllocs()
	b.SetBytes(int64(len(src)))
	for b.Loop() {
		if _, _, err := svgsanitize.Sanitize(src, svgsanitize.Limits{}); err != nil {
			b.Fatal(err)
		}
	}
}
