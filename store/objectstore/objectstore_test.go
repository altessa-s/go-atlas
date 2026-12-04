// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/altessa-s/go-atlas/store/objectstore"

	httpclient "github.com/altessa-s/go-atlas-net/http/client"
)

func localPolicy(t testing.TB) *httpclient.EgressPolicy {
	t.Helper()
	p, err := httpclient.NewEgressPolicy([]httpclient.EgressRule{{CIDR: netip.MustParsePrefix("127.0.0.0/8")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func newClient(t testing.TB, policy *httpclient.EgressPolicy, endpoint string, opts ...objectstore.Option) *objectstore.Client {
	t.Helper()
	defaults := []objectstore.Option{
		objectstore.WithEndpoint(endpoint), objectstore.WithBucket("reports"), objectstore.WithPathStyle(),
		objectstore.WithAccessKey("test"), objectstore.WithSecretKey("test"), objectstore.WithRegion("us-east-1"),
	}
	c, err := objectstore.New(policy, append(defaults, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestObjectOperations(t *testing.T) {
	t.Parallel()
	const key = "nested/café +?%"
	const data = "sample"
	const mediaType = "application/example"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=test/") ||
			r.Header.Get("X-Amz-Content-Sha256") == "" {
			t.Error("missing SigV4 headers")
		}
		if r.URL.RawQuery == "location=" {
			if r.Method != http.MethodGet || r.URL.Path != "/base/reports" {
				t.Errorf("bucket request = %s %s", r.Method, r.URL)
			}
			return
		}
		if got := r.URL.EscapedPath(); got != "/base/reports/nested/caf%C3%A9%20%2B%3F%25" {
			t.Errorf("escaped path = %q", got)
		}
		switch r.Method {
		case http.MethodPut:
			b, err := io.ReadAll(r.Body)
			if err != nil || string(b) != data || r.ContentLength != int64(len(data)) || r.Header.Get("Content-Type") != mediaType {
				t.Errorf("PUT body = %q, length = %d, type = %q, error = %v", b, r.ContentLength, r.Header.Get("Content-Type"), err)
			}
		case http.MethodGet:
			w.Header().Set("Content-Type", mediaType)
			// Flush headers to exercise the streaming limit without Content-Length.
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
			_, _ = io.WriteString(w, data)
		case http.MethodDelete:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "<Error><Code>NoSuchKey</Code></Error>")
		default:
			t.Errorf("unexpected method = %s", r.Method)
		}
	}))
	t.Cleanup(srv.Close)
	c := newClient(t, localPolicy(t), srv.URL+"/base")
	if err := c.Head(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.Put(t.Context(), key, []byte(data), mediaType); err != nil {
		t.Fatal(err)
	}
	b, typ, err := c.Get(t.Context(), key, int64(len(data)))
	if err != nil || string(b) != data || typ != mediaType {
		t.Fatalf("Get = %q, %q, %v", b, typ, err)
	}
	if b, typ, err := c.Get(t.Context(), key, int64(len(data)-1)); !errors.Is(err, objectstore.ErrTooLarge) || b != nil || typ != "" {
		t.Fatalf("bounded Get = %q, %q, %v", b, typ, err)
	}
	if err := c.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
}

func TestResponseClasses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code string
		status     int
		want       error
	}{
		{"redirect", "", 307, objectstore.ErrRejected},
		{"unavailable", "", 503, objectstore.ErrUnavailable},
		{"denied", "AccessDenied", 403, objectstore.ErrAccessDenied},
		{"missing bucket", "NoSuchBucket", 404, objectstore.ErrNoSuchBucket},
		{"missing key", "NoSuchKey", 404, objectstore.ErrNotFound},
		{"service size limit", "EntityTooLarge", 400, objectstore.ErrTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", tc.code)
			}))
			t.Cleanup(srv.Close)
			c := newClient(t, localPolicy(t), srv.URL)
			if _, _, err := c.Get(t.Context(), "sample", 10); !errors.Is(err, tc.want) {
				t.Errorf("Get error = %v, want %v", err, tc.want)
			}
			if count := requests.Load(); count != 1 {
				t.Errorf("requests = %d, want 1", count)
			}
		})
	}
}

func TestInvalidKeysAndPolicy(t *testing.T) {
	t.Parallel()
	c := newClient(t, nil, "http://127.0.0.1:1")
	for _, key := range []string{"", "/", "a//b", "a/", "/b", "a/../b", "a/./b", strings.Repeat("a", 1025), "\xff"} {
		if err := c.Delete(t.Context(), key); !errors.Is(err, objectstore.ErrInvalidRequest) {
			t.Errorf("Delete(%q) = %v", key, err)
		}
	}
	if err := c.Head(t.Context()); !errors.Is(err, objectstore.ErrPolicyRefused) {
		t.Errorf("Head = %v, want policy refusal", err)
	}
}

func TestLostMutationReply(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	c := newClient(t, localPolicy(t), srv.URL)
	if err := c.Put(t.Context(), "key", []byte("data"), ""); !errors.Is(err, objectstore.ErrUncertain) {
		t.Errorf("Put = %v, want uncertain", err)
	}
	if err := c.Delete(t.Context(), "key"); !errors.Is(err, objectstore.ErrUncertain) {
		t.Errorf("Delete = %v, want uncertain", err)
	}
}

func TestGatewayMutationReply(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadGateway, http.StatusGatewayTimeout} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, http.StatusText(status), status)
			}))
			t.Cleanup(srv.Close)
			c := newClient(t, localPolicy(t), srv.URL)
			if err := c.Put(t.Context(), "key", []byte("data"), ""); !errors.Is(err, objectstore.ErrUncertain) {
				t.Errorf("Put = %v, want uncertain", err)
			}
			if err := c.Delete(t.Context(), "key"); !errors.Is(err, objectstore.ErrUncertain) {
				t.Errorf("Delete = %v, want uncertain", err)
			}
			if _, _, err := c.Get(t.Context(), "key", 10); !errors.Is(err, objectstore.ErrUnavailable) {
				t.Errorf("Get = %v, want unavailable", err)
			}
		})
	}
}

func TestNotFoundResponseBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"oversized message", "<Error><Code>NoSuchBucket</Code><Message>" + strings.Repeat("x", 4096) + "</Message></Error>", objectstore.ErrNoSuchBucket},
		{"truncated after code", "<Error><Code>NoSuchBucket</Code>", objectstore.ErrNoSuchBucket},
		{"other field before code", "<Error><Message>missing</Message><Code>NoSuchBucket</Code></Error>", objectstore.ErrNoSuchBucket},
		{"empty", "", objectstore.ErrRejected},
		{"truncated code", "<Error><Code>NoSuchKey", objectstore.ErrRejected},
		{"nested code", "<Error><Message><Code>NoSuchKey</Code></Message></Error>", objectstore.ErrRejected},
		{"unexpected root", "<Other><Code>NoSuchKey</Code></Other>", objectstore.ErrRejected},
		{"code outside limit", "<Error>" + strings.Repeat(" ", 4096) + "<Code>NoSuchKey</Code></Error>", objectstore.ErrRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			c := newClient(t, localPolicy(t), srv.URL)
			if err := c.Delete(t.Context(), "key"); !errors.Is(err, tc.want) {
				t.Errorf("Delete = %v, want %v", err, tc.want)
			}
			if _, _, err := c.Get(t.Context(), "key", 10); !errors.Is(err, tc.want) {
				t.Errorf("Get = %v, want %v", err, tc.want)
			}
		})
	}
}
