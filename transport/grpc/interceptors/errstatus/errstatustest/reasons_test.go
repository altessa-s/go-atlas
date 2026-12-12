// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package errstatustest_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/errstatus"
	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/errstatus/errstatustest"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

func reasonStatus(t *testing.T, code codes.Code, reason, domain string) *status.Status {
	t.Helper()
	st, err := status.New(code, "m").WithDetails(&errdetails.ErrorInfo{Reason: reason, Domain: domain})
	require.NoError(t, err)
	return st
}

func TestConverterStatusesAndReasons(t *testing.T) {
	t.Parallel()

	byField := errstatus.ErrorConverter{
		Matcher: func(context.Context, error) bool { return true },
		Convert: func(_ context.Context, err error) *status.Status {
			if fe, ok := err.(*coreerrs.FieldError); ok && fe.Field == "pageToken" {
				return reasonStatus(t, codes.InvalidArgument, errstatus.ReasonInvalidPageToken, "svc.example.com")
			}
			return reasonStatus(t, codes.Unavailable, errstatus.ReasonDependencyUnavailable, "svc.example.com")
		},
	}
	statuses := errstatustest.ConverterStatuses([]errstatus.ErrorConverter{byField})
	require.Len(t, statuses, len(errstatustest.Probes))
	require.Equal(t, []string{"DEPENDENCY_UNAVAILABLE", "INVALID_PAGE_TOKEN"}, errstatustest.Reasons(t, "svc.example.com", statuses...))
}

func TestReasonsReportsWrongDomainAndSharedCode(t *testing.T) {
	t.Parallel()

	inner := &testing.T{}
	errstatustest.Reasons(inner, "svc.example.com",
		reasonStatus(t, codes.FailedPrecondition, errstatus.ReasonListingTooBroad, "svc.example.com"))
	require.True(t, inner.Failed(), "LISTING_TOO_BROAD with FAILED_PRECONDITION")

	inner = &testing.T{}
	errstatustest.Reasons(inner, "svc.example.com", reasonStatus(t, codes.NotFound, "THING_NOT_FOUND", "other.example.com"))
	require.True(t, inner.Failed(), "another domain")
}

func TestConstantValues(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "reasons.go")
	require.NoError(t, os.WriteFile(path, []byte(`package c

const ErrorDomain = "svc.example.com"

const (
	ReasonA = "A_REASON"
	ReasonB = "B_REASON"
	notAString = 3
)

var Ignored = "VAR"
`), 0o600))
	require.Equal(t, []string{"A_REASON", "B_REASON"}, errstatustest.ConstantValues(t, path, "ErrorDomain"))
}
