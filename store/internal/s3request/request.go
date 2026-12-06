// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package s3request

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/smithy-go/encoding/httpbinding"

	"golang.org/x/net/http/httpguts"

	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// DefaultRegion is used when the probe supplies no signing region.
const DefaultRegion = "us-east-1"

// ErrInvalidRequest identifies an invalid target or signing input.
var ErrInvalidRequest = errors.New("s3: invalid request")

var (
	dnsBucketName  = regexp.MustCompile(`^[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?)*$`)
	pathBucketName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
)

// NewSigner returns a SigV4 signer for already escaped S3 paths.
func NewSigner() *v4.Signer {
	return v4.NewSigner(func(o *v4.SignerOptions) {
		o.DisableURIPathEscaping = true
	})
}

// Sign sets the payload hash and signs the request using static credentials.
func Sign(signer *v4.Signer, r *http.Request, accessKey, secretKey, region string, body []byte) error {
	sum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(sum[:])
	r.Header.Set("X-Amz-Content-Sha256", payloadHash)
	creds := aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secretKey}
	if err := signer.SignHTTP(r.Context(), creds, r, payloadHash, "s3", cmp.Or(region, DefaultRegion), time.Now()); err != nil {
		return fmt.Errorf("%w: signing failed", ErrInvalidRequest)
	}
	// The signer inserts the access key ID and region into Authorization.
	// Validate the generated value before the transport sees the request.
	if !httpguts.ValidHeaderFieldValue(r.Header.Get("Authorization")) {
		return fmt.Errorf("%w: invalid authorization header", ErrInvalidRequest)
	}
	return nil
}

// ValidObjectBucket reports whether a bucket is a single safe path segment.
func ValidObjectBucket(bucket string) bool { return pathBucketName.MatchString(bucket) }

// BucketURL constructs the addressed bucket URL.
func BucketURL(endpoint, bucket string, virtualHosted bool) (*url.URL, error) {
	switch {
	case bucket == "":
		return nil, fmt.Errorf("%w: bucket name is required", ErrInvalidRequest)
	case bucket == "." || bucket == ".." || strings.ContainsAny(bucket, `/\%?#`):
		return nil, fmt.Errorf("%w: bucket name must be a single path segment", ErrInvalidRequest)
	}

	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, fmt.Errorf("%w: endpoint must be an http or https URL", ErrInvalidRequest)
	}

	// The signer and the HTTP transport must use the same host.
	u.Host, err = httpguts.PunycodeHostPort(u.Host)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid endpoint host", ErrInvalidRequest)
	}
	u.RawQuery, u.Fragment, u.ForceQuery = "", "", false

	if virtualHosted {
		if !dnsBucketName.MatchString(bucket) || net.ParseIP(u.Hostname()) != nil || strings.Contains(u.Hostname(), ":") {
			return nil, fmt.Errorf("%w: virtual-hosted addressing requires DNS names", ErrInvalidRequest)
		}

		u.Host = bucket + "." + u.Host

		return u, nil
	}

	return u.JoinPath(url.PathEscape(bucket)), nil
}

// ObjectURL appends the literal key without normalizing its path segments.
func ObjectURL(base *url.URL, key string) *url.URL {
	u := *base
	// Keep slash and dot segments in the key and encode the other reserved
	// bytes as SigV4 requires. JoinPath would change the object name.
	escaped := u.EscapedPath()
	if !strings.HasSuffix(escaped, "/") {
		u.Path += "/"
		escaped += "/"
	}
	u.Path += key
	u.RawPath = escaped + httpbinding.EscapePath(key, false)

	return &u
}

// AttachBody supplies a fixed-length, non-replayable payload. The caller
// closes it before returning control of the backing bytes to its caller.
func AttachBody(r *http.Request, data []byte) func() {
	if len(data) == 0 {
		return func() {}
	}
	body := &objectBody{reader: bytes.NewReader(data)}
	r.Body, r.ContentLength = body, int64(len(data))
	return func() { _ = body.Close() }
}

// objectBody detaches the caller's bytes on close even if a transport
// returns before its body-writing goroutine exits.
type objectBody struct {
	mu     sync.Mutex
	reader *bytes.Reader
}

func (b *objectBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.reader == nil {
		return 0, io.ErrClosedPipe
	}

	return b.reader.Read(p)
}

func (b *objectBody) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.reader = nil

	return nil
}
