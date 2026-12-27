// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	httpclient "github.com/altessa-s/go-atlas-net/http/client"
)

var (
	// ErrInvalidRequest means a configuration or request argument is invalid.
	ErrInvalidRequest = errors.New("objectstore: invalid request")
	// ErrNotFound means the object does not exist.
	ErrNotFound = errors.New("objectstore: object not found")
	// ErrAccessDenied means the server refused access.
	ErrAccessDenied = errors.New("objectstore: access denied")
	// ErrNoSuchBucket means the bucket does not exist.
	ErrNoSuchBucket = errors.New("objectstore: bucket not found")
	// ErrTooLarge means the object exceeded a byte limit.
	ErrTooLarge = errors.New("objectstore: object too large")
	// ErrUnreachable means the endpoint could not be reached.
	ErrUnreachable = errors.New("objectstore: endpoint unreachable")
	// ErrTLS means TLS negotiation or verification failed.
	ErrTLS = errors.New("objectstore: TLS failure")
	// ErrTimeout means the time limit ran out.
	ErrTimeout = errors.New("objectstore: timeout")
	// ErrUnavailable means the endpoint could not complete the operation.
	ErrUnavailable = errors.New("objectstore: endpoint unavailable")
	// ErrUncertain means a mutation was sent but its result could not be confirmed.
	ErrUncertain = errors.New("objectstore: mutation outcome uncertain")
	// ErrPolicyRefused means the egress policy refused the destination.
	ErrPolicyRefused = errors.New("objectstore: destination refused by egress policy")
	// ErrRejected means the server rejected the operation with an unexpected status.
	ErrRejected = errors.New("objectstore: request rejected")
)

// ResponseError reports an HTTP failure using a safe class and status.
type ResponseError struct {
	StatusCode int
	cause      error
}

// Error implements error.
func (e *ResponseError) Error() string { return fmt.Sprintf("%s (HTTP %d)", e.cause, e.StatusCode) }

// Unwrap returns the error class for errors.Is.
func (e *ResponseError) Unwrap() error { return e.cause }

// Kind classifies a transport failure.
type Kind int

// Transport failure kinds.
const (
	// KindUnreachable is a failure to reach the endpoint.
	KindUnreachable Kind = iota
	// KindPolicy is a destination refused by the egress policy before connecting.
	KindPolicy
	// KindTLS is a TLS handshake or certificate failure.
	KindTLS
	// KindTimeout is an exhausted time limit.
	KindTimeout
)

// String returns the lower-case name of the kind.
func (k Kind) String() string {
	switch k {
	case KindUnreachable:
		return "unreachable"
	case KindPolicy:
		return "policy"
	case KindTLS:
		return "tls"
	case KindTimeout:
		return "timeout"
	default:
		return "unknown"
	}
}

// TransportError reports that no HTTP response was received.
type TransportError struct {
	// Kind tells why the request got no response.
	Kind Kind
	// cause holds a safe detail for structured matching.
	cause error
}

// Error implements error.
func (e *TransportError) Error() string {
	return "objectstore: transport failure (" + e.Kind.String() + ")"
}

// Unwrap returns the underlying error.
func (e *TransportError) Unwrap() error { return e.cause }

// Is matches the sentinel of the error's kind.
func (e *TransportError) Is(target error) bool {
	if target == ErrUnavailable {
		return e.Kind != KindPolicy
	}
	switch e.Kind {
	case KindPolicy:
		return target == ErrPolicyRefused
	case KindTLS:
		return target == ErrTLS
	case KindTimeout:
		return target == ErrTimeout
	default:
		return target == ErrUnreachable
	}
}

func transportError(err error, written bool) error {
	switch {
	case errors.Is(err, httpclient.ErrSSRFBlocked):
		refusal := &TransportError{Kind: KindPolicy, cause: httpclient.ErrSSRFBlocked}
		if detail := httpclient.IsSSRFError(err); detail != nil {
			refusal.cause = detail
		}
		return refusal
	case written:
		return ErrUncertain
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case isTLS(err):
		return &TransportError{Kind: KindTLS}
	case errors.Is(err, context.DeadlineExceeded):
		return &TransportError{Kind: KindTimeout, cause: context.DeadlineExceeded}
	default:
		if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
			return &TransportError{Kind: KindTimeout}
		}
		return &TransportError{Kind: KindUnreachable}
	}
}

func isTLS(err error) bool {
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return true
	}

	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return true
	}

	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return true
	}

	if _, ok := errors.AsType[x509.CertificateInvalidError](err); ok {
		return true
	}

	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return true
	}

	_, ok := errors.AsType[*tls.AlertError](err)

	return ok
}

const maxErrorBytes = 4 << 10

// readErrorCode stops as soon as a complete Error/Code is available. The
// diagnostic fields that follow it can be large or arrive only partially.
func readErrorCode(body io.Reader) string {
	dec := xml.NewDecoder(io.LimitReader(body, maxErrorBytes))
	var root xml.StartElement
	for {
		token, err := dec.Token()
		if err != nil {
			return ""
		}
		if start, ok := token.(xml.StartElement); ok {
			root = start
			break
		}
	}
	if root.Name.Local != "Error" {
		return ""
	}
	for {
		token, err := dec.Token()
		if err != nil {
			return ""
		}
		switch t := token.(type) {
		case xml.EndElement:
			return ""
		case xml.StartElement:
			if t.Name == (xml.Name{Space: root.Name.Space, Local: "Code"}) {
				var code struct {
					Text  string    `xml:",chardata"`
					Child *struct{} `xml:",any"`
				}
				if err := dec.DecodeElement(&code, &t); err != nil || code.Child != nil {
					return ""
				}
				return code.Text
			}
			if err := dec.Skip(); err != nil {
				return ""
			}
		}
	}
}

func responseError(resp *http.Response, method string, bucketCheck bool) error {
	status := resp.StatusCode
	if (method == http.MethodPut || method == http.MethodDelete) &&
		(status == http.StatusBadGateway || status == http.StatusGatewayTimeout) {
		return ErrUncertain
	}
	switch readErrorCode(resp.Body) {
	case "AccessDenied", "InvalidAccessKeyId", "SignatureDoesNotMatch":
		return ErrAccessDenied
	case "NoSuchBucket":
		return ErrNoSuchBucket
	case "NoSuchKey":
		if !bucketCheck && method != http.MethodPut {
			return ErrNotFound
		}
	case "EntityTooLarge":
		return ErrTooLarge
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ErrAccessDenied
	case status == http.StatusNotFound && method == http.MethodPut:
		return ErrNoSuchBucket
	case status == http.StatusRequestEntityTooLarge:
		return ErrTooLarge
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError:
		return ErrUnavailable
	default:
		return ErrRejected
	}
}
