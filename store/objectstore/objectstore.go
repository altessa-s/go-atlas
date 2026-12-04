// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/altessa-s/go-atlas/store/internal/s3request"

	"golang.org/x/net/http/httpguts"

	httpclient "github.com/altessa-s/go-atlas-net/http/client"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

const maxKeyBytes = 1024

// Client operates on one S3-compatible bucket and is safe for concurrent use.
type Client struct {
	base                         *url.URL
	http                         *http.Client
	signer                       *v4.Signer
	accessKey, secretKey, region string
	timeout                      time.Duration
}

// New validates the bucket configuration and constructs a guarded client.
// A nil policy allows public destinations.
func New(policy *httpclient.EgressPolicy, opts ...Option) (*Client, error) {
	o := newOptions(opts...)
	if !s3request.ValidObjectBucket(o.bucket) {
		return nil, fmt.Errorf("%w: invalid bucket", ErrInvalidRequest)
	}
	if strings.TrimSpace(o.accessKey) == "" || strings.TrimSpace(o.secretKey) == "" || strings.TrimSpace(o.region) == "" ||
		!httpguts.ValidHeaderFieldValue(o.accessKey) || !httpguts.ValidHeaderFieldValue(o.region) {
		return nil, fmt.Errorf("%w: invalid credentials or region", ErrInvalidRequest)
	}
	if o.timeout <= 0 {
		return nil, fmt.Errorf("%w: timeout must be positive", ErrInvalidRequest)
	}
	base, err := s3request.BucketURL(o.endpoint, o.bucket, !o.pathStyle)
	if err != nil {
		return nil, ErrInvalidRequest
	}
	// HTTP/1.1 on fresh connections avoids transport-level replay. Preserve
	// stored bytes even when an object carries Content-Encoding: gzip.
	transport := httpclient.DefaultPooledTransport()
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.DisableKeepAlives = true
	transport.DisableCompression = true
	return &Client{
		base: base,
		http: httpclient.New(
			httpclient.WithEgressPolicy(policy),
			httpclient.WithTransport(transport),
			httpclient.WithoutRetry(),
			httpclient.WithoutRedirects(),
		),
		signer:    s3request.NewSigner(),
		accessKey: o.accessKey, secretKey: o.secretKey, region: o.region, timeout: o.timeout,
	}, nil
}

// Put uploads body with its exact length. The caller must keep body unchanged
// until Put returns. An empty contentType uses application/octet-stream.
func (c *Client) Put(ctx context.Context, key string, body []byte, contentType string) error {
	contentType = cmp.Or(contentType, "application/octet-stream")
	if !httpguts.ValidHeaderFieldValue(contentType) {
		return fmt.Errorf("%w: invalid content type", ErrInvalidRequest)
	}
	return c.do(ctx, http.MethodPut, key, body, contentType, nil)
}

// Get downloads at most maxBytes of object data and returns its Content-Type.
// A zero limit permits only an empty object.
func (c *Client) Get(ctx context.Context, key string, maxBytes int64) (data []byte, contentType string, err error) {
	if maxBytes < 0 {
		return nil, "", fmt.Errorf("%w: negative byte limit", ErrInvalidRequest)
	}
	err = c.do(ctx, http.MethodGet, key, nil, "", func(resp *http.Response) error {
		if resp.ContentLength > maxBytes {
			return ErrTooLarge
		}
		// Read one extra byte to distinguish a body exactly at the limit.
		limit := min(maxBytes, math.MaxInt64-1) + 1
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, limit))
		if int64(len(b)) > maxBytes {
			return ErrTooLarge
		}
		if readErr != nil {
			return transportError(readErr, false)
		}
		data, contentType = b, resp.Header.Get("Content-Type")
		return nil
	})
	return data, contentType, err
}

// Delete removes an object. A missing object is treated as success.
func (c *Client) Delete(ctx context.Context, key string) error {
	err := c.do(ctx, http.MethodDelete, key, nil, "", nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// Head checks access to the bucket using GetBucketLocation. It requires
// s3:GetBucketLocation on the bucket.
func (c *Client) Head(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "", nil, "", nil)
}

func (c *Client) do(ctx context.Context, method, key string, body []byte, contentType string, receive func(*http.Response) error) error {
	bucketCheck := method == http.MethodGet && receive == nil
	target := c.base
	if bucketCheck {
		u := *target
		u.RawQuery = "location="
		target = &u
	} else {
		if !validKey(key) {
			return fmt.Errorf("%w: invalid object key", ErrInvalidRequest)
		}
		target = s3request.ObjectURL(target, key)
	}

	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var written atomic.Bool
	if method == http.MethodPut || method == http.MethodDelete {
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				if info.Err == nil {
					written.Store(true)
				}
			},
		})
	}
	r, err := http.NewRequestWithContext(ctx, method, target.String(), http.NoBody)
	if err != nil {
		return ErrInvalidRequest
	}
	defer s3request.AttachBody(r, body)()

	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	if err = s3request.Sign(c.signer, r, c.accessKey, c.secretKey, c.region, body); err != nil {
		return ErrInvalidRequest
	}
	resp, err := c.http.Do(r)
	if err != nil {
		return transportError(err, written.Load())
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return responseError(resp, bucketCheck || method == http.MethodPut)
	}
	if receive != nil {
		return receive(resp)
	}
	return nil
}

func validKey(key string) bool {
	if len(key) > maxKeyBytes || !utf8.ValidString(key) {
		return false
	}
	for segment := range strings.SplitSeq(key, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}
