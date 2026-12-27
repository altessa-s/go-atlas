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

// redactedClient is the only representation String, GoString, and Format emit.
// The access key and secret key stay reachable only through the unexported fields.
const redactedClient = "objectstore.Client{[REDACTED]}"

// String redacts credentials for %v, %+v, %s, and other string verbs.
func (Client) String() string { return redactedClient }

// GoString redacts credentials for %#v and other Go-syntax printers.
func (Client) GoString() string { return redactedClient }

// Format redacts credentials for every fmt verb, including those that do not
// consult String or GoString.
func (Client) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, redactedClient)
}

// New validates the bucket configuration and constructs a guarded client.
// A nil policy allows public destinations.
func New(policy *httpclient.EgressPolicy, opts ...Option) (*Client, error) {
	o := newOptions(opts...)
	if strings.TrimSpace(o.accessKey) == "" || strings.TrimSpace(o.secretKey) == "" || strings.TrimSpace(o.region) == "" ||
		!httpguts.ValidHeaderFieldValue(o.accessKey) || !httpguts.ValidHeaderFieldValue(o.region) {
		return nil, fmt.Errorf("%w: invalid credentials or region", ErrInvalidRequest)
	}
	if o.timeout <= 0 {
		return nil, fmt.Errorf("%w: timeout must be positive", ErrInvalidRequest)
	}
	base, err := bucketURL(o.endpoint, o.bucket, !o.pathStyle)
	if err != nil {
		return nil, err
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
			// Classify each request independently of earlier transport failures.
			httpclient.WithoutCircuitBreaker(),
			httpclient.WithoutRetry(),
			httpclient.WithoutRedirects(),
		),
		signer:    newSigner(),
		accessKey: o.accessKey, secretKey: o.secretKey, region: o.region, timeout: o.timeout,
	}, nil
}

// MaxUploadBytes is the maximum body size accepted by Put.
const MaxUploadBytes = 64 << 20

// Put uploads body with its exact length. The caller must keep body and any
// metadata unchanged until Put returns. An empty contentType uses
// application/octet-stream.
func (c *Client) Put(ctx context.Context, key string, body []byte, contentType string, opts ...UploadOption) error {
	if len(body) > MaxUploadBytes {
		return ErrTooLarge
	}
	target, err := c.objectTarget(key)
	if err != nil {
		return err
	}
	headers, err := uploadHeaders(contentType, newUploadOptions(opts...).metadata)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPut, target, body, headers, nil)
	return err
}

func uploadHeaders(contentType string, metadata map[string]string) (http.Header, error) {
	contentType = cmp.Or(contentType, "application/octet-stream")
	if !httpguts.ValidHeaderFieldValue(contentType) {
		return nil, fmt.Errorf("%w: invalid content type", ErrInvalidRequest)
	}
	h := make(http.Header, 1+len(metadata))
	h.Set("Content-Type", contentType)
	for key, value := range metadata {
		name := "X-Amz-Meta-" + key
		if key == "" || !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			return nil, fmt.Errorf("%w: invalid object metadata", ErrInvalidRequest)
		}
		if h.Values(name) != nil {
			return nil, fmt.Errorf("%w: duplicate object metadata key", ErrInvalidRequest)
		}
		h.Set(name, value)
	}
	return h, nil
}

// Get downloads at most maxBytes of object data and returns its Content-Type.
// A zero limit permits only an empty object.
func (c *Client) Get(ctx context.Context, key string, maxBytes int64) (data []byte, contentType string, err error) {
	if maxBytes < 0 {
		return nil, "", fmt.Errorf("%w: negative byte limit", ErrInvalidRequest)
	}
	target, err := c.objectTarget(key)
	if err != nil {
		return nil, "", err
	}
	_, err = c.do(ctx, http.MethodGet, target, nil, nil, func(resp *http.Response) error {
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
	target, err := c.objectTarget(key)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodDelete, target, nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// Head checks access to the bucket using GetBucketLocation. It requires
// s3:GetBucketLocation on the bucket.
func (c *Client) Head(ctx context.Context) error {
	target := *c.base
	target.RawQuery = "location="
	_, err := c.do(ctx, http.MethodGet, &target, nil, nil, nil)
	return err
}

// HeadBucket sends a signed HEAD and returns the raw HTTP status, including
// redirects and errors. If no response arrives, it returns zero and an error.
func (c *Client) HeadBucket(ctx context.Context) (status int, err error) {
	return c.do(ctx, http.MethodHead, c.base, nil, nil, nil)
}

func (c *Client) objectTarget(key string) (*url.URL, error) {
	if !validKey(key) {
		return nil, fmt.Errorf("%w: invalid object key", ErrInvalidRequest)
	}
	return objectURL(c.base, key), nil
}

func (c *Client) do(
	ctx context.Context, method string, target *url.URL, body []byte, headers http.Header, receive func(*http.Response) error,
) (int, error) {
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
		return 0, ErrInvalidRequest
	}
	defer attachBody(r, body)()

	if headers != nil {
		r.Header = headers
	}
	if err = sign(c.signer, r, c.accessKey, c.secretKey, c.region, body); err != nil {
		return 0, err
	}
	resp, err := c.http.Do(r)
	if err != nil {
		return 0, transportError(err, written.Load())
	}
	defer func() { _ = resp.Body.Close() }()

	status := resp.StatusCode
	if method == http.MethodHead {
		return status, nil
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		bucketCheck := method == http.MethodGet && receive == nil
		return status, &ResponseError{StatusCode: status, cause: responseError(resp, method, bucketCheck)}
	}
	if receive != nil {
		return status, receive(resp)
	}
	return status, nil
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
