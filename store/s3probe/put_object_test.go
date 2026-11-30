// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package s3probe_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/store/s3probe"
)

func TestPutObjectSignsRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, key, path, body, contentType, region string
		metadata                                   map[string]string
	}{
		{
			name: "literal key and metadata", key: "a//../café +%?:#@", path: "/s3/reports/a//../caf%C3%A9%20%2B%25%3F%3A%23%40",
			body: "report", contentType: "text/markdown", region: "eu-west-1", metadata: map[string]string{"Source": "delivery"},
		},
		{name: "empty object with defaults", key: "empty", path: "/s3/reports/empty"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			type received struct {
				request *http.Request
				body    []byte
				err     error
			}
			got := make(chan received, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				got <- received{r.Clone(r.Context()), body, err}
			}))
			t.Cleanup(srv.Close)

			req := s3probe.PutObjectRequest{
				Request: request(srv.URL+"/s3/?ignored=secret#fragment", true),
				Key:     tc.key, Body: []byte(tc.body), ContentType: tc.contentType, Metadata: tc.metadata,
			}
			req.Region = tc.region
			require.NoError(t, s3probe.New(allowLoopback(t)).PutObject(t.Context(), req))

			result := <-got
			r := result.request
			require.NoError(t, result.err)
			assert.Equal(t, tc.body, string(result.body))
			assert.Equal(t, int64(len(tc.body)), r.ContentLength)
			assert.Empty(t, r.TransferEncoding)
			assert.Equal(t, http.MethodPut, r.Method)
			assert.Equal(t, tc.path, r.RequestURI)
			assert.Equal(t, strings.TrimPrefix(srv.URL, "http://"), r.Host)

			contentType, region := "application/octet-stream", s3probe.DefaultRegion
			if tc.contentType != "" {
				contentType, region = tc.contentType, tc.region
			}
			assert.Equal(t, contentType, r.Header.Get("Content-Type"))

			date := r.Header.Get("X-Amz-Date")
			_, err := time.Parse("20060102T150405Z", date)
			require.NoError(t, err)
			payloadHash := fmt.Sprintf("%x", sha256.Sum256([]byte(tc.body)))
			assert.Equal(t, payloadHash, r.Header.Get("X-Amz-Content-Sha256"))

			signed := "content-type;host;x-amz-content-sha256;x-amz-date"
			canonical := fmt.Sprintf("content-type:%s\nhost:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n", contentType, r.Host, payloadHash, date)
			if tc.body != "" {
				signed = "content-length;" + signed
				canonical = fmt.Sprintf("content-length:%d\n", len(tc.body)) + canonical
			}
			if tc.metadata != nil {
				assert.Equal(t, "delivery", r.Header.Get("X-Amz-Meta-Source"))
				signed += ";x-amz-meta-source"
				canonical += "x-amz-meta-source:delivery\n"
			}
			canonical = "PUT\n" + tc.path + "\n\n" + canonical + "\n" + signed + "\n" + payloadHash
			assert.Equal(t, sigV4Authorization(req.Request, date, region, signed, canonical), r.Header.Get("Authorization"))
		})
	}
}

func sigV4Authorization(req s3probe.Request, date, region, signed, canonical string) string {
	sum := func(key []byte, value string) []byte {
		h := hmac.New(sha256.New, key)
		_, _ = io.WriteString(h, value)

		return h.Sum(nil)
	}
	day := date[:8]
	scope := day + "/" + region + "/s3/aws4_request"
	key := sum(sum(sum(sum([]byte("AWS4"+req.SecretKey), day), region), "s3"), "aws4_request")
	stringToSign := fmt.Sprintf("AWS4-HMAC-SHA256\n%s\n%s\n%x", date, scope, sha256.Sum256([]byte(canonical)))

	return "AWS4-HMAC-SHA256 Credential=" + req.AccessKey + "/" + scope + ", SignedHeaders=" + signed +
		", Signature=" + hex.EncodeToString(sum(key, stringToSign))
}

func TestPutObjectResponseErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
		reply  string
		want   error
	}{
		{name: "denied", status: http.StatusForbidden, want: s3probe.ErrAccessDenied},
		{name: "signature", status: http.StatusBadRequest, reply: "<Error><Code>SignatureDoesNotMatch</Code></Error>", want: s3probe.ErrAccessDenied},
		{name: "missing bucket", status: http.StatusNotFound, want: s3probe.ErrNoSuchBucket},
		{name: "large by status", status: http.StatusRequestEntityTooLarge, want: s3probe.ErrTooLarge},
		{
			name: "large by code", status: http.StatusBadRequest, want: s3probe.ErrTooLarge,
			reply: "<Error><Code>EntityTooLarge</Code><Message>secret-value AKIATEST private/+</Message></Error>",
		},
		{
			name: "code outside read cap", status: http.StatusBadRequest, want: s3probe.ErrRejected,
			reply: "<Error>" + strings.Repeat(" ", 8<<10) + "<Code>EntityTooLarge</Code></Error>",
		},
		{name: "unavailable", status: http.StatusServiceUnavailable, want: s3probe.ErrUnavailable},
		{name: "redirect", status: http.StatusTemporaryRedirect, want: s3probe.ErrRejected},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			}))
			t.Cleanup(srv.Close)

			req := s3probe.PutObjectRequest{Request: request(srv.URL, true), Key: "private/+", Body: []byte("payload")}
			err := s3probe.New(allowLoopback(t)).PutObject(t.Context(), req)
			require.ErrorIs(t, err, tc.want)

			var putErr *s3probe.PutObjectError
			require.ErrorAs(t, err, &putErr)
			assert.Equal(t, tc.status, putErr.StatusCode)
			assert.EqualValues(t, 1, hits.Load())
			assert.NotContains(t, err.Error(), req.Key)
			assert.NotContains(t, err.Error(), req.AccessKey)
			assert.NotContains(t, err.Error(), req.SecretKey)
		})
	}
}

func TestPutObjectTransportErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		trusted bool
		handler func(http.ResponseWriter, *http.Request)
		want    error
		hits    int32
	}{
		{
			name: "reply lost", trusted: true, want: s3probe.ErrUncertain, hits: 1,
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				conn, _, err := http.NewResponseController(w).Hijack()
				if err == nil {
					_ = conn.Close()
				}
			},
		},
		{
			name: "timeout after body", trusted: true, want: s3probe.ErrUncertain, hits: 1,
			handler: func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				<-r.Context().Done()
			},
		},
		{name: "unreachable", trusted: true, want: s3probe.ErrUnavailable},
		{name: "draft refused on dial", want: s3probe.ErrPolicyRefused, handler: http.NotFound},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				tc.handler(w, r)
			}))
			t.Cleanup(srv.Close)
			if tc.handler == nil {
				srv.Close()
			}

			req := s3probe.PutObjectRequest{Request: request(srv.URL, tc.trusted), Key: "private/+", Body: []byte("payload")}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := s3probe.New(allowLoopback(t)).PutObject(ctx, req)
			require.ErrorIs(t, err, tc.want)
			assert.Equal(t, tc.hits, hits.Load())
			assert.NotContains(t, err.Error(), req.Key)
			assert.NotContains(t, err.Error(), srv.URL)
		})
	}
}

func TestPutObjectLocalRejection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*s3probe.PutObjectRequest)
		want   error
	}{
		{
			name: "body limit", want: s3probe.ErrTooLarge,
			mutate: func(r *s3probe.PutObjectRequest) { r.Body = make([]byte, s3probe.MaxPutObjectBytes+1) },
		},
		{
			name: "metadata injection", want: s3probe.ErrInvalidRequest,
			mutate: func(r *s3probe.PutObjectRequest) { r.Metadata = map[string]string{"name": "first\r\nsecond"} },
		},
		{
			name: "duplicate metadata", want: s3probe.ErrInvalidRequest,
			mutate: func(r *s3probe.PutObjectRequest) { r.Metadata = map[string]string{"name": "first", "Name": "second"} },
		},
		{
			name: "missing key", want: s3probe.ErrInvalidRequest,
			mutate: func(r *s3probe.PutObjectRequest) { r.Key = "" },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv, hits := statusServer(t, http.StatusOK)
			req := s3probe.PutObjectRequest{Request: request(srv.URL, true), Key: "object"}
			tc.mutate(&req)

			require.ErrorIs(t, s3probe.New(allowLoopback(t)).PutObject(t.Context(), req), tc.want)
			assert.Zero(t, hits.Load())
		})
	}
}
