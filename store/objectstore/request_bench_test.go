// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore

import (
	"net/http"
	"testing"
)

func BenchmarkSignUpload(b *testing.B) {
	base, err := bucketURL("https://s3.example.com", "reports", false)
	if err != nil {
		b.Fatal(err)
	}
	target := objectURL(base, "nested/café +.txt").String()
	signer := newSigner()
	payload := make([]byte, 4096)
	b.ReportAllocs()
	for b.Loop() {
		r, err := http.NewRequestWithContext(b.Context(), http.MethodPut, target, http.NoBody)
		if err != nil {
			b.Fatal(err)
		}
		closeBody := attachBody(r, payload)
		err = sign(signer, r, "test", "test", DefaultRegion, payload)
		closeBody()
		if err != nil {
			b.Fatal(err)
		}
	}
}
