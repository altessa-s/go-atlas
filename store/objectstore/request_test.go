// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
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

func TestTimeoutOption(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts []Option
		want time.Duration
	}{
		{name: "default", want: DefaultTimeout},
		{name: "zero", opts: []Option{WithTimeout(0)}, want: DefaultTimeout},
		{name: "zero preserves previous option", opts: []Option{WithTimeout(time.Second), WithTimeout(0)}, want: time.Second},
		{name: "negative", opts: []Option{WithTimeout(-5 * time.Second)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := []Option{WithEndpoint("https://s3.example.com"), WithBucket("reports"),
				WithAccessKey("test-access"), WithSecretKey("test-secret"), WithRegion(DefaultRegion)}
			c, err := New(nil, append(args, tc.opts...)...)
			if tc.want == 0 {
				if !errors.Is(err, ErrInvalidRequest) {
					t.Fatalf("New() error = %v, want ErrInvalidRequest", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.timeout != tc.want {
				t.Errorf("timeout = %v, want %v", c.timeout, tc.want)
			}
		})
	}
}

func TestSignedEndpointPrefix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ prefix, escaped string }{
		{"/base+v1", "/base%2Bv1"},
		{"/a:b", "/a%3Ab"},
		{"/a@b", "/a%40b"},
		{"/a=b", "/a%3Db"},
		{"/!$&'()*+,;=", "/%21%24%26%27%28%29%2A%2B%2C%3B%3D"},
		{"/caf%c3%a9/a%2fb/%252B/%7e", "/caf%C3%A9/a%2Fb/%252B/~"},
	} {
		t.Run(tc.prefix, func(t *testing.T) {
			t.Parallel()
			for _, virtual := range []bool{false, true} {
				base, err := bucketURL("https://s3.example.com"+tc.prefix, "reports", virtual)
				if err != nil {
					t.Fatal(err)
				}
				expected := tc.escaped
				if !virtual {
					expected += "/reports"
				}

				location := *base
				location.RawQuery = "location="
				checkSignedPath(t, http.MethodHead, base, expected)
				checkSignedPath(t, http.MethodGet, &location, expected)
				checkSignedPath(t, http.MethodPut, objectURL(base, "object+key"), expected+"/object%2Bkey")
			}
		})
	}
}

func checkSignedPath(t *testing.T, method string, target *url.URL, escaped string) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, target.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const access, secret, region = "test-access", "test-secret", "us-east-1"
	signer := newSigner()
	if err := sign(signer, r, access, secret, region, nil); err != nil {
		t.Fatal(err)
	}
	signingTime, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	if err != nil {
		t.Fatal(err)
	}
	want := r.Clone(t.Context())
	want.URL.RawPath = escaped
	want.Header.Del("Authorization")
	creds := aws.Credentials{AccessKeyID: access, SecretAccessKey: secret}
	if err := signer.SignHTTP(t.Context(), creds, want, r.Header.Get("X-Amz-Content-Sha256"), "s3", region, signingTime); err != nil {
		t.Fatal(err)
	}
	if r.Header.Get("Authorization") != want.Header.Get("Authorization") {
		t.Errorf("%s signature for %q differs from signature for %q", method, r.URL.EscapedPath(), escaped)
	}
	if got := r.URL.EscapedPath(); got != escaped {
		t.Errorf("%s escaped path = %q, want %q", method, got, escaped)
	}
}

func TestClientFormattingRedactsCredentials(t *testing.T) {
	t.Parallel()
	const access, secret = "test-access-id", "test-secret-key"
	client := Client{accessKey: access, secretKey: secret}
	if client.String() != redactedClient || client.GoString() != redactedClient {
		t.Fatalf("String/GoString = %q / %q", client.String(), client.GoString())
	}
	for _, value := range []any{client, &client} {
		for _, format := range []string{"%+v", "%#v", "%v", "%s", "%q", "%x"} {
			got := fmt.Sprintf(format, value)
			if strings.Contains(got, access) || strings.Contains(got, secret) {
				t.Errorf("%s exposed credentials: %s", format, got)
			}
		}
	}
}

func FuzzClientFormattingRedactsCredentials(f *testing.F) {
	f.Add("test-access-id", "test-secret-key")
	f.Add("access-id-\r\n", "secret\x00value")
	f.Fuzz(func(t *testing.T, access, secret string) {
		client := Client{accessKey: access, secretKey: secret}
		for _, format := range []string{"%+v", "%#v", "%x"} {
			if fmt.Sprintf(format, client) != "objectstore.Client{[REDACTED]}" ||
				fmt.Sprintf(format, &client) != "objectstore.Client{[REDACTED]}" {
				t.Errorf("%s did not produce the redacted representation", format)
			}
		}
	})
}
