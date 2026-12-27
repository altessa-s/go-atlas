// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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

const (
	// Virtual-hosted names follow S3 DNS rules. Sixty-three bytes is also the
	// maximum DNS label, so the name limit bounds every dot-separated label.
	minVirtualHostedBucketBytes = 3
	maxVirtualHostedBucketBytes = 63
)

var (
	ipv4LikeBucket = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`)
	dnsBucketName  = regexp.MustCompile(`^[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?)*$`)
	pathBucketName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
)

// newSigner returns a SigV4 signer for already escaped S3 paths.
func newSigner() *v4.Signer {
	return v4.NewSigner(func(o *v4.SignerOptions) {
		o.DisableURIPathEscaping = true
	})
}

// sign sets the payload hash and signs the request using static credentials.
func sign(signer *v4.Signer, r *http.Request, accessKey, secretKey, region string, body []byte) error {
	sum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(sum[:])
	r.Header.Set("X-Amz-Content-Sha256", payloadHash)
	creds := aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secretKey}
	if err := signer.SignHTTP(r.Context(), creds, r, payloadHash, "s3", region, time.Now()); err != nil {
		return fmt.Errorf("%w: signing failed", ErrInvalidRequest)
	}
	// The signer inserts the access key ID and region into Authorization.
	// Validate the generated value before the transport sees the request.
	if !httpguts.ValidHeaderFieldValue(r.Header.Get("Authorization")) {
		return fmt.Errorf("%w: invalid authorization header", ErrInvalidRequest)
	}
	return nil
}

// bucketURL constructs the addressed bucket URL.
func bucketURL(endpoint, bucket string, virtualHosted bool) (*url.URL, error) {
	if !pathBucketName.MatchString(bucket) {
		return nil, fmt.Errorf("%w: invalid bucket name", ErrInvalidRequest)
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
	// Reject dot segments before path-style JoinPath resolves them away.
	if err = rejectEndpointDotSegments(u.EscapedPath()); err != nil {
		return nil, err
	}

	if virtualHosted {
		if len(bucket) < minVirtualHostedBucketBytes || len(bucket) > maxVirtualHostedBucketBytes ||
			ipv4LikeBucket.MatchString(bucket) || !dnsBucketName.MatchString(bucket) ||
			net.ParseIP(u.Hostname()) != nil || strings.Contains(u.Hostname(), ":") {
			return nil, fmt.Errorf("%w: virtual-hosted addressing requires DNS names", ErrInvalidRequest)
		}

		u.Host = bucket + "." + u.Host
	} else {
		// PathEscape keeps the validated bucket a single segment for the transport and for gosec.
		u = u.JoinPath(url.PathEscape(bucket))
	}

	// Work on escaped path segments so an encoded slash stays in its segment.
	rawPath, err := sigV4RawPath(u.EscapedPath())
	if err != nil {
		return nil, err
	}
	u.RawPath = rawPath

	return u, nil
}

// rejectEndpointDotSegments rejects "." and ".." after one URL unescape, whether
// the endpoint wrote them literally or as percent-encoding.
func rejectEndpointDotSegments(escaped string) error {
	for segment := range strings.SplitSeq(escaped, "/") {
		if _, err := decodeEndpointSegment(segment); err != nil {
			return err
		}
	}
	return nil
}

func sigV4RawPath(escaped string) (string, error) {
	var path strings.Builder
	for i, segment := range strings.Split(escaped, "/") {
		decoded, err := decodeEndpointSegment(segment)
		if err != nil {
			return "", err
		}
		if i > 0 {
			path.WriteByte('/')
		}
		// encodeSep keeps a decoded "%2F" inside its original segment.
		path.WriteString(httpbinding.EscapePath(decoded, true))
	}
	return path.String(), nil
}

func decodeEndpointSegment(segment string) (string, error) {
	decoded, err := url.PathUnescape(segment)
	if err != nil || decoded == "." || decoded == ".." {
		return "", fmt.Errorf("%w: invalid endpoint path segment", ErrInvalidRequest)
	}
	return decoded, nil
}

// objectURL appends the literal key without normalizing its path segments.
func objectURL(base *url.URL, key string) *url.URL {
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

// attachBody supplies a fixed-length, non-replayable payload. The caller
// closes it before returning control of the backing bytes to its caller.
func attachBody(r *http.Request, data []byte) func() {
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
