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

func responseError(resp *http.Response, bucketNotFound bool) error {
	var reply struct {
		XMLName xml.Name `xml:"Error"`
		Code    string   `xml:"Code"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, maxErrorBytes)).Decode(&reply); err == nil {
		switch reply.Code {
		case "AccessDenied", "InvalidAccessKeyId", "SignatureDoesNotMatch":
			return ErrAccessDenied
		case "NoSuchBucket":
			return ErrNoSuchBucket
		case "NoSuchKey", "NotFound":
			if !bucketNotFound {
				return ErrNotFound
			}
		case "EntityTooLarge":
			return ErrTooLarge
		}
	}
	switch status := resp.StatusCode; {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ErrAccessDenied
	case status == http.StatusNotFound && bucketNotFound:
		return ErrNoSuchBucket
	case status == http.StatusNotFound:
		return ErrNotFound
	case status == http.StatusRequestEntityTooLarge:
		return ErrTooLarge
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError:
		return ErrUnavailable
	default:
		return fmt.Errorf("%w (HTTP %d)", ErrRejected, status)
	}
}
