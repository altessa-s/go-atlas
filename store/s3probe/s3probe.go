// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package s3probe

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"golang.org/x/net/http/httpguts"

	httpclient "github.com/altessa-s/go-atlas-net/http/client"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

const (
	// DefaultRegion is the signing region used when a request names none.
	DefaultRegion = "us-east-1"
	// DefaultTimeout bounds a request that names no timeout.
	DefaultTimeout = 10 * time.Second

	signingService = "s3"
	// emptyPayloadHash is the hex SHA-256 of the empty body of HeadBucket.
	emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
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
		signer: v4.NewSigner(func(o *v4.SignerOptions) {
			o.DisableURIPathEscaping = true
		}),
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

	if err = p.sign(httpReq, req, emptyPayloadHash); err != nil {
		return Result{}, err
	}

	resp, err := p.client(req.Trusted).Do(httpReq) //nolint:bodyclose // closed by httpclient.CloseBody below
	if err != nil {
		return Result{}, classify(err)
	}
	defer httpclient.CloseBody(resp.Body)

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))

	return Result{StatusCode: resp.StatusCode}, nil
}

func (p *Prober) sign(r *http.Request, req Request, payloadHash string) error {
	r.Header.Set("X-Amz-Content-Sha256", payloadHash)

	creds := aws.Credentials{AccessKeyID: req.AccessKey, SecretAccessKey: req.SecretKey}
	region := cmp.Or(req.Region, DefaultRegion)

	if err := p.signer.SignHTTP(r.Context(), creds, r, payloadHash, signingService, region, time.Now()); err != nil {
		return fmt.Errorf("%w: signing failed", ErrInvalidRequest)
	}

	// The signer inserts the access key ID and region into Authorization.
	// Validate the generated value before the transport sees the request.
	if !httpguts.ValidHeaderFieldValue(r.Header.Get("Authorization")) {
		return fmt.Errorf("%w: invalid authorization header", ErrInvalidRequest)
	}

	return nil
}

func (p *Prober) client(trusted bool) *http.Client {
	if trusted {
		return p.trusted
	}

	return p.untrusted
}

// bucketURL builds a bucket URL and validates the shared request fields.
func bucketURL(req Request, virtualHosted bool) (*url.URL, error) {
	switch {
	case req.AccessKey == "" || req.SecretKey == "":
		return nil, fmt.Errorf("%w: access keys are required", ErrInvalidRequest)
	case req.Bucket == "":
		return nil, fmt.Errorf("%w: bucket name is required", ErrInvalidRequest)
	case req.Bucket == "." || req.Bucket == ".." || strings.ContainsAny(req.Bucket, `/\%?#`):
		return nil, fmt.Errorf("%w: bucket name must be a single path segment", ErrInvalidRequest)
	}

	u, err := url.Parse(req.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, fmt.Errorf("%w: endpoint must be an http or https URL", ErrInvalidRequest)
	}

	u.RawQuery, u.Fragment, u.ForceQuery = "", "", false

	if virtualHosted {
		if !dnsBucketName.MatchString(req.Bucket) || net.ParseIP(u.Hostname()) != nil || strings.Contains(u.Hostname(), ":") {
			return nil, fmt.Errorf("%w: virtual-hosted addressing requires DNS names", ErrInvalidRequest)
		}

		u.Host = req.Bucket + "." + u.Host

		return u, nil
	}

	return u.JoinPath(url.PathEscape(req.Bucket)), nil
}
