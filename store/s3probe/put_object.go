// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package s3probe

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sync/atomic"
	"unicode/utf8"

	"github.com/altessa-s/go-atlas/store/internal/s3request"

	"golang.org/x/net/http/httpguts"

	httpclient "github.com/altessa-s/go-atlas-net/http/client"
)

// MaxPutObjectBytes is the maximum body size accepted by PutObject.
const MaxPutObjectBytes = 64 << 20

// PutObjectRequest describes a single upload to an S3-compatible bucket.
type PutObjectRequest struct {
	Request
	// Key is the literal object key, up to 1024 UTF-8 bytes. Slashes are preserved.
	Key string
	// ContentType is the object's media type. Empty uses application/octet-stream.
	ContentType string
	// Body supplies the payload and its exact size. It may be empty and must
	// remain unchanged until PutObject returns.
	Body []byte
	// Metadata contains optional HTTP header names (without x-amz-meta-)
	// and values. Keys are case-insensitive.
	Metadata map[string]string
	// VirtualHosted prepends the bucket to the endpoint hostname. The
	// default addresses the bucket in the URL path.
	VirtualHosted bool
}

// PutObject uploads an object with a signed, fixed-length PUT. It returns nil
// when the endpoint confirms the upload with a 2xx status. A lost reply after
// the request was written returns [ErrUncertain].
func (p *Prober) PutObject(ctx context.Context, req PutObjectRequest) error {
	if len(req.Body) > MaxPutObjectBytes {
		return &PutObjectError{cause: ErrTooLarge}
	}

	target, err := objectURL(req)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, cmp.Or(req.Timeout, DefaultTimeout))
	defer cancel()

	var written atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				written.Store(true)
			}
		},
	})

	r, err := http.NewRequestWithContext(ctx, http.MethodPut, target.String(), http.NoBody)
	if err != nil {
		return ErrInvalidRequest
	}
	defer s3request.AttachBody(r, req.Body)()

	if err = setObjectHeaders(r.Header, req); err != nil {
		return err
	}

	if err = s3request.Sign(p.signer, r, req.AccessKey, req.SecretKey, req.Region, req.Body); err != nil {
		return requestError(err)
	}

	resp, err := p.client(req.Trusted).Do(r) //nolint:bodyclose // closed by httpclient.CloseBody below
	if err != nil {
		return putTransportError(err, written.Load())
	}
	defer httpclient.CloseBody(resp.Body)

	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		return nil
	}

	return &PutObjectError{StatusCode: resp.StatusCode, cause: putResponseError(resp)}
}

func objectURL(req PutObjectRequest) (*url.URL, error) {
	if !s3request.ValidObjectBucket(req.Bucket) {
		return nil, fmt.Errorf("%w: invalid bucket name", ErrInvalidRequest)
	}
	if req.Key == "" || len(req.Key) > 1024 || !utf8.ValidString(req.Key) {
		return nil, fmt.Errorf("%w: invalid object key", ErrInvalidRequest)
	}

	u, err := bucketURL(req.Request, req.VirtualHosted)
	if err != nil {
		return nil, err
	}

	return s3request.ObjectURL(u, req.Key), nil
}

func setObjectHeaders(h http.Header, req PutObjectRequest) error {
	contentType := cmp.Or(req.ContentType, "application/octet-stream")
	if !httpguts.ValidHeaderFieldValue(contentType) {
		return fmt.Errorf("%w: invalid content type", ErrInvalidRequest)
	}
	h.Set("Content-Type", contentType)

	for key, value := range req.Metadata {
		name := "X-Amz-Meta-" + key
		if key == "" || !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			return fmt.Errorf("%w: invalid object metadata", ErrInvalidRequest)
		}
		if h.Values(name) != nil {
			return fmt.Errorf("%w: duplicate object metadata key", ErrInvalidRequest)
		}
		h.Set(name, value)
	}

	return nil
}

func putResponseError(resp *http.Response) error {
	// S3 sometimes uses a generic status (for example, 400 EntityTooLarge).
	// Only recognize known codes. Remote messages may echo request details.
	var reply struct {
		XMLName xml.Name `xml:"Error"`
		Code    string   `xml:"Code"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, maxDrainBytes)).Decode(&reply); err == nil {
		switch reply.Code {
		case "AccessDenied", "InvalidAccessKeyId", "SignatureDoesNotMatch":
			return ErrAccessDenied
		case "NoSuchBucket":
			return ErrNoSuchBucket
		case "EntityTooLarge":
			return ErrTooLarge
		}
	}

	switch status := resp.StatusCode; {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ErrAccessDenied
	case status == http.StatusNotFound:
		return ErrNoSuchBucket
	case status == http.StatusRequestEntityTooLarge:
		return ErrTooLarge
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError:
		return ErrUnavailable
	default:
		return ErrRejected
	}
}

func putTransportError(err error, written bool) error {
	if written {
		return &PutObjectError{cause: ErrUncertain}
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}

	var cause error
	switch kindOf(err) {
	case KindUnreachable:
		cause = ErrUnreachable
	case KindPolicy:
		return ErrPolicyRefused
	case KindTimeout:
		cause = ErrTimeout
	case KindTLS:
		cause = ErrTLS
	}

	return &PutObjectError{cause: fmt.Errorf("%w (%w)", ErrUnavailable, cause)}
}
