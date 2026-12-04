// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package objectstore

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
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
	// ErrUnavailable means the endpoint could not complete the operation.
	ErrUnavailable = errors.New("objectstore: endpoint unavailable")
	// ErrUncertain means a mutation was sent but its result could not be confirmed.
	ErrUncertain = errors.New("objectstore: mutation outcome uncertain")
	// ErrPolicyRefused means the egress policy refused the destination.
	ErrPolicyRefused = errors.New("objectstore: destination refused by egress policy")
	// ErrRejected means the server rejected the operation with an unexpected status.
	ErrRejected = errors.New("objectstore: request rejected")
)

func transportError(err error, written bool) error {
	switch {
	case errors.Is(err, httpclient.ErrSSRFBlocked):
		return ErrPolicyRefused
	case written:
		return ErrUncertain
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: %w", ErrUnavailable, context.DeadlineExceeded)
	default:
		return ErrUnavailable
	}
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
	case status == http.StatusRequestEntityTooLarge:
		return ErrTooLarge
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError:
		return ErrUnavailable
	default:
		return fmt.Errorf("%w (HTTP %d)", ErrRejected, status)
	}
}
