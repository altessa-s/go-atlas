// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package s3probe

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/altessa-s/go-atlas/store/internal/s3request"

	httpclient "github.com/altessa-s/go-atlas-net/http/client"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

const (
	// DefaultRegion is the signing region used when a request names none.
	DefaultRegion = s3request.DefaultRegion
	// DefaultTimeout bounds a request that names no timeout.
	DefaultTimeout = 10 * time.Second

	// maxDrainBytes bounds how much of a response body is read before it is closed.
	maxDrainBytes = 4 << 10
)

// Request describes one bucket check.
type Request struct {
	// Endpoint is the service URL, http or https, without the bucket.
	Endpoint string
	// Bucket is the bucket name. HeadBucket addresses it path-style.
	Bucket string
	// AccessKey is the access key id.
	AccessKey string
	// SecretKey is the secret access key. It is never logged or placed in errors.
	SecretKey string
	// Region is the signing region; empty means [DefaultRegion].
	Region string
	// Timeout bounds the whole call; zero means [DefaultTimeout].
	Timeout time.Duration
	// Trusted selects the egress policy: true for a stored configuration
	// (the configured policy), false for a draft (public addresses outside the deny rules).
	Trusted bool
}

// Result is the answer of the service to HeadBucket.
type Result struct {
	// StatusCode is the HTTP status of the response. Redirects are not
	// followed, so a 3xx status is reported as is.
	StatusCode int
}

// Prober sends bucket checks and object uploads. It is safe for concurrent use.
type Prober struct {
	trusted   *http.Client
	untrusted *http.Client
	signer    *v4.Signer
}

// New returns a Prober whose trusted requests run under policy. Draft requests
// admit public destinations outside the policy's deny rules. With a nil
// policy both paths admit public addresses.
func New(policy *httpclient.EgressPolicy) *Prober {
	newClient := func(policy *httpclient.EgressPolicy) *http.Client {
		return httpclient.New(
			httpclient.WithEgressPolicy(policy),
			httpclient.WithoutRetry(),
			httpclient.WithoutRedirects(),
		)
	}

	return &Prober{
		trusted:   newClient(policy),
		untrusted: newClient(policy.ForUntrustedTargets()),
		signer:    s3request.NewSigner(),
	}
}

// HeadBucket checks access to the bucket of req with a signed HeadBucket
// request. It returns the HTTP status of the answer, or a [*TransportError]
// when there was none, or [ErrInvalidRequest] when the request is malformed.
func (p *Prober) HeadBucket(ctx context.Context, req Request) (Result, error) {
	target, err := bucketURL(req, false)
	if err != nil {
		return Result{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, cmp.Or(req.Timeout, DefaultTimeout))
	defer cancel()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodHead, target.String(), http.NoBody)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err) //nolint:errorlint // the cause is a detail, not a class
	}

	if err = s3request.Sign(p.signer, httpReq, req.AccessKey, req.SecretKey, req.Region, nil); err != nil {
		return Result{}, requestError(err)
	}

	resp, err := p.client(req.Trusted).Do(httpReq) //nolint:bodyclose // closed by httpclient.CloseBody below
	if err != nil {
		return Result{}, classify(err)
	}
	defer httpclient.CloseBody(resp.Body)

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))

	return Result{StatusCode: resp.StatusCode}, nil
}

func (p *Prober) client(trusted bool) *http.Client {
	if trusted {
		return p.trusted
	}

	return p.untrusted
}

// bucketURL builds a bucket URL and validates the shared request fields.
func bucketURL(req Request, virtualHosted bool) (*url.URL, error) {
	if req.AccessKey == "" || req.SecretKey == "" {
		return nil, fmt.Errorf("%w: access keys are required", ErrInvalidRequest)
	}
	target, err := s3request.BucketURL(req.Endpoint, req.Bucket, virtualHosted)
	return target, requestError(err)
}

func requestError(err error) error {
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err) //nolint:errorlint // preserve the public error class
	}
	return nil
}
