// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore

import (
	"net/http"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func TestSignUnicodeEndpoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, host string
		virtual    bool
	}{
		{"path style", "xn--caf-dma.example:9000", false},
		{"virtual hosted", "reports.xn--caf-dma.example:9000", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := bucketURL("https://café.example:9000/base", "reports", tc.virtual)
			if err != nil {
				t.Fatal(err)
			}
			r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u.String(), nil)
			if err != nil {
				t.Fatal(err)
			}
			signer := newSigner()
			const accessKey, secretKey, region = "test", "test", "us-east-1"
			if err := sign(signer, r, accessKey, secretKey, region, nil); err != nil {
				t.Fatal(err)
			}
			signingTime, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
			if err != nil {
				t.Fatal(err)
			}

			wire := r.Clone(t.Context())
			wire.URL.Host, wire.Host = tc.host, tc.host
			wire.Header.Del("Authorization")
			creds := aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secretKey}
			if err := signer.SignHTTP(t.Context(), creds, wire, r.Header.Get("X-Amz-Content-Sha256"), "s3", region, signingTime); err != nil {
				t.Fatal(err)
			}
			if r.Header.Get("Authorization") != wire.Header.Get("Authorization") {
				t.Errorf("signature for %q differs from signature for wire host %q", r.Host, wire.Host)
			}
		})
	}
}
