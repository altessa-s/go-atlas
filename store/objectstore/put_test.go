// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore_test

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

	"github.com/altessa-s/go-atlas/store/objectstore"
)

func TestPutObjectSignsRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, key, path, body, contentType, region string
		metadata                                   map[string]string
	}{
		{
			name: "literal key and metadata", key: "nested/café +%?:#@", path: "/s3/reports/nested/caf%C3%A9%20%2B%25%3F%3A%23%40",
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

			client := pathClient(t, localPolicy(t), srv.URL+"/s3/?ignored=secret#fragment", objectstore.WithRegion(tc.region))
			require.NoError(t, client.Put(t.Context(), tc.key, []byte(tc.body), tc.contentType, objectstore.WithMetadata(tc.metadata)))

			result := <-got
			r := result.request
			require.NoError(t, result.err)
			assert.Equal(t, tc.body, string(result.body))
			assert.Equal(t, int64(len(tc.body)), r.ContentLength)
			assert.Empty(t, r.TransferEncoding)
			assert.Equal(t, http.MethodPut, r.Method)
			assert.Equal(t, tc.path, r.RequestURI)
			assert.Equal(t, strings.TrimPrefix(srv.URL, "http://"), r.Host)

			contentType, region := "application/octet-stream", objectstore.DefaultRegion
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
			assert.Equal(t, sigV4Authorization(date, region, signed, canonical), r.Header.Get("Authorization"))
		})
	}
}

func sigV4Authorization(date, region, signed, canonical string) string {
	sum := func(key []byte, value string) []byte {
		h := hmac.New(sha256.New, key)
		_, _ = io.WriteString(h, value)

		return h.Sum(nil)
	}
	day := date[:8]
	scope := day + "/" + region + "/s3/aws4_request"
	key := sum(sum(sum(sum([]byte("AWS4"+probeSecretKey), day), region), "s3"), "aws4_request")
	stringToSign := fmt.Sprintf("AWS4-HMAC-SHA256\n%s\n%s\n%x", date, scope, sha256.Sum256([]byte(canonical)))

	return "AWS4-HMAC-SHA256 Credential=" + probeAccessKey + "/" + scope + ", SignedHeaders=" + signed +
		", Signature=" + hex.EncodeToString(sum(key, stringToSign))
}

func TestMutationTransportErrors(t *testing.T) {
	t.Parallel()

	dropReply := func(w http.ResponseWriter, r *http.Request) {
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
	}
	tests := []struct {
		name    string
		draft   bool
		method  string
		handler func(http.ResponseWriter, *http.Request)
		want    error
		hits    int32
	}{
		{name: "upload reply lost", handler: dropReply, want: objectstore.ErrUncertain, hits: 1},
		{name: "delete reply lost", method: http.MethodDelete, handler: dropReply, want: objectstore.ErrUncertain, hits: 1},
		{
			name: "timeout after body", want: objectstore.ErrUncertain, hits: 1,
			handler: func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				<-r.Context().Done()
			},
		},
		{name: "unreachable", want: objectstore.ErrUnavailable},
		{name: "draft refused on dial", draft: true, want: objectstore.ErrPolicyRefused, handler: http.NotFound},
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

			p := localPolicy(t)
			if tc.draft {
				p = p.ForUntrustedTargets()
			}
			client := pathClient(t, p, srv.URL)
			const key = "private/+"
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var err error
			if tc.method == http.MethodDelete {
				err = client.Delete(ctx, key)
			} else {
				err = client.Put(ctx, key, []byte("payload"), "")
			}
			require.ErrorIs(t, err, tc.want)
			assert.Equal(t, tc.hits, hits.Load())
			assert.NotContains(t, err.Error(), key)
			assert.NotContains(t, err.Error(), srv.URL)
		})
	}
}

func TestPutLocalRejection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, key, contentType string
		metadata               map[string]string
		size                   int
		want                   error
	}{
		{name: "body limit", key: "object", size: objectstore.MaxUploadBytes + 1, want: objectstore.ErrTooLarge},
		{name: "content type injection", key: "object", contentType: "text/plain\r\nInjected: yes", want: objectstore.ErrInvalidRequest},
		{name: "metadata injection", key: "object", metadata: map[string]string{"name": "first\r\nsecond"}, want: objectstore.ErrInvalidRequest},
		{name: "duplicate metadata", key: "object", metadata: map[string]string{"name": "first", "Name": "second"}, want: objectstore.ErrInvalidRequest},
		{name: "missing key", want: objectstore.ErrInvalidRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv, hits := statusServer(t, http.StatusOK)
			client := pathClient(t, localPolicy(t), srv.URL)
			err := client.Put(t.Context(), tc.key, make([]byte, tc.size), tc.contentType, objectstore.WithMetadata(tc.metadata))
			require.ErrorIs(t, err, tc.want)
			assert.Zero(t, hits.Load())
		})
	}
}
