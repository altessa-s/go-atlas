// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/store/objectstore"

	httpclient "github.com/altessa-s/go-atlas-net/http/client"
)

var loopback = netip.MustParsePrefix("127.0.0.0/8")

func policy(t *testing.T, allow, deny []httpclient.EgressRule) *httpclient.EgressPolicy {
	t.Helper()

	p, err := httpclient.NewEgressPolicy(allow, deny)
	require.NoError(t, err)

	return p
}

const (
	probeAccessKey = "AKIATEST"
	probeSecretKey = "secret-value"
)

func pathClient(t testing.TB, p *httpclient.EgressPolicy, endpoint string, opts ...objectstore.Option) *objectstore.Client {
	t.Helper()
	opts = append([]objectstore.Option{
		objectstore.WithAccessKey(probeAccessKey), objectstore.WithSecretKey(probeSecretKey),
	}, opts...)
	return newClient(t, p, endpoint, opts...)
}

// statusServer answers every request with status and counts the requests.
func statusServer(t *testing.T, status int) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)

		if status >= 300 && status < 400 {
			w.Header().Set("Location", "http://127.0.0.1:1/elsewhere")
		}

		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)

	return srv, &hits
}

func TestHeadBucketStatuses(t *testing.T) {
	t.Parallel()

	for _, status := range []int{200, 301, 400, 401, 403, 404, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			srv, hits := statusServer(t, status)
			gotStatus, err := pathClient(t, localPolicy(t), srv.URL).HeadBucket(t.Context())

			require.NoError(t, err)
			assert.Equal(t, status, gotStatus)
			assert.EqualValues(t, 1, hits.Load(), "redirects and retries must not repeat the request")
		})
	}
}

func TestHeadBucketSignsPathStyleRequest(t *testing.T) {
	t.Parallel()

	requests := make(chan *http.Request, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Clone(r.Context())
	}))
	t.Cleanup(srv.Close)

	_, err := pathClient(t, localPolicy(t), srv.URL+"/gateway/").HeadBucket(t.Context())
	require.NoError(t, err)

	got := <-requests
	assert.Equal(t, http.MethodHead, got.Method)
	assert.Equal(t, "/gateway/reports", got.URL.Path)

	auth := got.Header.Get("Authorization")
	assert.True(t, strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIATEST/"), auth)
	assert.Contains(t, auth, "/us-east-1/s3/aws4_request")
	assert.NotContains(t, auth, probeSecretKey)
	assert.NotEmpty(t, got.Header.Get("X-Amz-Date"))
	assert.NotEmpty(t, got.Header.Get("X-Amz-Content-Sha256"))

	client := pathClient(t, localPolicy(t), srv.URL+"/gateway/", objectstore.WithRegion("eu-west-1"))
	_, err = client.HeadBucket(t.Context())
	require.NoError(t, err)
	assert.Contains(t, (<-requests).Header.Get("Authorization"), "/eu-west-1/s3/aws4_request")
}

func TestHeadBucketTransportErrors(t *testing.T) {
	t.Parallel()

	t.Run("unreachable", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.NotFoundHandler())
		endpoint := srv.URL
		srv.Close()

		_, err := pathClient(t, localPolicy(t), endpoint).HeadBucket(t.Context())

		require.ErrorIs(t, err, objectstore.ErrUnreachable)
		assert.NotErrorIs(t, err, objectstore.ErrPolicyRefused)

		te, ok := errors.AsType[*objectstore.TransportError](err)
		require.True(t, ok)
		assert.Equal(t, objectstore.KindUnreachable, te.Kind)
	})

	t.Run("tls", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewTLSServer(http.NotFoundHandler())
		t.Cleanup(srv.Close)

		_, err := pathClient(t, localPolicy(t), srv.URL).HeadBucket(t.Context())

		require.ErrorIs(t, err, objectstore.ErrTLS)
	})

	t.Run("timeout", func(t *testing.T) {
		t.Parallel()

		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			<-release
		}))
		t.Cleanup(func() {
			close(release)
			srv.Close()
		})

		client := pathClient(t, localPolicy(t), srv.URL, objectstore.WithTimeout(100*time.Millisecond))
		_, err := client.HeadBucket(t.Context())

		require.ErrorIs(t, err, objectstore.ErrTimeout)
	})
}

func TestHeadBucketEgressPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		policy  func(t *testing.T) *httpclient.EgressPolicy
		trusted bool
		refused bool
	}{
		{name: "saved with allow connects", policy: func(t *testing.T) *httpclient.EgressPolicy { return localPolicy(t) }, trusted: true},
		{name: "draft with the same allow is refused", policy: func(t *testing.T) *httpclient.EgressPolicy { return localPolicy(t) }, refused: true},
		{name: "saved without a rule is refused", policy: func(*testing.T) *httpclient.EgressPolicy { return nil }, trusted: true, refused: true},
		{
			name: "saved with an empty policy is refused",
			policy: func(t *testing.T) *httpclient.EgressPolicy {
				return policy(t, nil, nil)
			},
			trusted: true,
			refused: true,
		},
		{
			name: "deny wins over allow",
			policy: func(t *testing.T) *httpclient.EgressPolicy {
				return policy(t, []httpclient.EgressRule{{CIDR: loopback}}, []httpclient.EgressRule{{CIDR: loopback}})
			},
			trusted: true,
			refused: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv, hits := statusServer(t, http.StatusOK)
			p := tc.policy(t)
			if !tc.trusted {
				p = p.ForUntrustedTargets()
			}
			gotStatus, err := pathClient(t, p, srv.URL).HeadBucket(t.Context())

			if !tc.refused {
				require.NoError(t, err)
				assert.Equal(t, http.StatusOK, gotStatus)
				assert.EqualValues(t, 1, hits.Load())

				return
			}

			require.ErrorIs(t, err, objectstore.ErrPolicyRefused)
			assert.NotErrorIs(t, err, objectstore.ErrUnreachable)
			assert.Zero(t, hits.Load(), "a refused destination must not be connected to")

			te, ok := errors.AsType[*objectstore.TransportError](err)
			require.True(t, ok)
			assert.Equal(t, objectstore.KindPolicy, te.Kind)
		})
	}
}

func TestHeadBucketDraftPublicDeny(t *testing.T) {
	t.Parallel()

	p := policy(t, nil, []httpclient.EgressRule{
		{CIDR: netip.MustParsePrefix("8.8.8.0/24")},
	})
	client := pathClient(t, p.ForUntrustedTargets(), "http://8.8.8.8:1", objectstore.WithTimeout(time.Second))
	gotStatus, err := client.HeadBucket(t.Context())
	require.ErrorIs(t, err, objectstore.ErrPolicyRefused)
	assert.NotErrorIs(t, err, objectstore.ErrUnreachable)
	assert.Zero(t, gotStatus)

	refusal := httpclient.IsSSRFError(err)
	require.NotNil(t, refusal)
	assert.Contains(t, refusal.Rule, "deny[0]")
}

func TestNewInvalidBucketConfiguration(t *testing.T) {
	t.Parallel()

	tests := map[string]objectstore.Option{
		"negative timeout":              objectstore.WithTimeout(-5 * time.Second),
		"no endpoint":                   nil,
		"unsupported":                   objectstore.WithEndpoint("ftp://host"),
		"credentials":                   objectstore.WithEndpoint("http://u:p@host"),
		"no bucket":                     nil,
		"bucket with path":              objectstore.WithBucket("a/b"),
		"bucket is dot":                 objectstore.WithBucket("."),
		"bucket is dot-dot":             objectstore.WithBucket(".."),
		"bucket with backslash":         objectstore.WithBucket(`a\b`),
		"bucket with backspace":         objectstore.WithBucket("a\x08"),
		"bucket with escaped traversal": objectstore.WithBucket("%2e%2e%2fother"),
		"no access key":                 nil,
		"no secret key":                 nil,
		"access key with CR/LF":         objectstore.WithAccessKey("key\r\nInvalid"),
		"region with CR/LF":             objectstore.WithRegion("region\r\nInvalid"),
	}

	for name, invalid := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv, hits := statusServer(t, http.StatusOK)
			opts := map[string]objectstore.Option{
				"no endpoint":   objectstore.WithEndpoint(srv.URL + "/gateway/"),
				"no bucket":     objectstore.WithBucket("reports"),
				"no access key": objectstore.WithAccessKey(probeAccessKey),
				"no secret key": objectstore.WithSecretKey(probeSecretKey),
			}
			delete(opts, name)
			args := []objectstore.Option{objectstore.WithPathStyle(), objectstore.WithRegion(objectstore.DefaultRegion)}
			for _, opt := range opts {
				args = append(args, opt)
			}
			if invalid != nil {
				args = append(args, invalid)
			}
			_, err := objectstore.New(localPolicy(t), args...)

			require.ErrorIs(t, err, objectstore.ErrInvalidRequest)
			assert.NotErrorIs(t, err, objectstore.ErrUnreachable)
			assert.NotContains(t, err.Error(), probeSecretKey)
			assert.Zero(t, hits.Load())
		})
	}
}

func TestKindString(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "policy", objectstore.KindPolicy.String())
	assert.Equal(t, "tls", objectstore.KindTLS.String())
	assert.Equal(t, "timeout", objectstore.KindTimeout.String())
	assert.Equal(t, "unreachable", objectstore.KindUnreachable.String())
	assert.Equal(t, "unknown", objectstore.Kind(99).String())
}

func TestHeadBucketRepeatedFailures(t *testing.T) {
	t.Parallel()

	t.Run("policy refusal", func(t *testing.T) {
		t.Parallel()
		client := pathClient(t, policy(t, nil, []httpclient.EgressRule{{CIDR: loopback}}), "http://127.0.0.1:1")
		for range 4 {
			_, err := client.HeadBucket(t.Context())
			require.ErrorIs(t, err, objectstore.ErrPolicyRefused)
		}
	})

	t.Run("caller cancellation", func(t *testing.T) {
		t.Parallel()
		srv, hits := statusServer(t, http.StatusOK)
		client := pathClient(t, localPolicy(t), srv.URL)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for range 3 {
			_, err := client.HeadBucket(ctx)
			require.ErrorIs(t, err, context.Canceled)
		}
		status, err := client.HeadBucket(t.Context())
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, status)
		assert.EqualValues(t, 1, hits.Load())
	})

	t.Run("in-flight cancellation", func(t *testing.T) {
		t.Parallel()
		started := make(chan struct{}, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Has("location") {
				w.WriteHeader(http.StatusOK)
				return
			}
			started <- struct{}{}
			<-r.Context().Done()
		}))
		t.Cleanup(srv.Close)

		client := pathClient(t, localPolicy(t), srv.URL)
		for range 3 {
			ctx, cancel := context.WithCancel(t.Context())
			result := make(chan error, 1)
			go func() {
				_, err := client.HeadBucket(ctx)
				result <- err
			}()
			select {
			case <-started:
				cancel()
			case err := <-result:
				cancel()
				t.Fatalf("request ended before reaching the server: %v", err)
			}
			require.ErrorIs(t, <-result, context.Canceled)
		}
		require.NoError(t, client.Head(t.Context()))
	})

	t.Run("TLS failure", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewTLSServer(http.NotFoundHandler())
		t.Cleanup(srv.Close)
		client := pathClient(t, localPolicy(t), srv.URL)
		for range 4 {
			_, err := client.HeadBucket(t.Context())
			require.ErrorIs(t, err, objectstore.ErrTLS)
		}
	})
}
