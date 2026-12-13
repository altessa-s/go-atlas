// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package errstatus

import "google.golang.org/grpc/codes"

// Shared reasons: conditions that every service names the same way, so that a
// caller handles each one once for all of them (AIP-193: "Services must use
// the same (reason, domain) pair for the same error"). [SharedReasons] holds
// the status code of each.
const (
	// ReasonVersionConflict: the etag of the request is stale; read again.
	ReasonVersionConflict = "VERSION_CONFLICT"
	// ReasonInvalidEtag: the etag of the request is malformed.
	ReasonInvalidEtag = "INVALID_ETAG"
	// ReasonInvalidFieldMask: the update mask names a path the method does not allow.
	ReasonInvalidFieldMask = "INVALID_FIELD_MASK"
	// ReasonImmutableField: the update mask names a field fixed at creation.
	ReasonImmutableField = "IMMUTABLE_FIELD"
	// ReasonInvalidPageToken: the page token is malformed or expired; read again from the first page.
	ReasonInvalidPageToken = "INVALID_PAGE_TOKEN"
	// ReasonInvalidFilter: the filter does not parse or names an unknown field.
	ReasonInvalidFilter = "INVALID_FILTER"
	// ReasonInvalidOrderBy: the order names an unknown field or direction.
	ReasonInvalidOrderBy = "INVALID_ORDER_BY"
	// ReasonListingTooBroad: a static rule of the method refuses the listing before it runs.
	ReasonListingTooBroad = "LISTING_TOO_BROAD"
	// ReasonIdempotencyKeyMismatch: the idempotency key was used with another payload.
	ReasonIdempotencyKeyMismatch = "IDEMPOTENCY_KEY_MISMATCH"
	// ReasonReferenceNotFound: a record of another service that the request references is missing.
	ReasonReferenceNotFound = "REFERENCE_NOT_FOUND"
	// ReasonReferenceDeleted: a record of another service that the request references is deleted.
	ReasonReferenceDeleted = "REFERENCE_DELETED"
	// ReasonOwnerMismatch: the acting user differs from the owner of the resource.
	ReasonOwnerMismatch = "OWNER_MISMATCH"
	// ReasonPermissionDenied: the resource lies outside the caller's scope, whether or not it exists.
	ReasonPermissionDenied = "PERMISSION_DENIED"
	// ReasonDependencyUnavailable: the database, the broker or a neighbor is unreachable or timed out; retry with backoff.
	ReasonDependencyUnavailable = "DEPENDENCY_UNAVAILABLE"
	// ReasonTransactionConflict: a database transaction lost a conflict; repeat the whole operation.
	ReasonTransactionConflict = "TRANSACTION_CONFLICT"
	// ReasonRateLimited: the caller sent too many calls; wait for RetryInfo.retry_delay.
	ReasonRateLimited = "RATE_LIMITED"
)

// SharedReasons maps each shared reason to the status code it always comes
// with.
var SharedReasons = map[string]codes.Code{
	ReasonVersionConflict:        codes.Aborted,
	ReasonInvalidEtag:            codes.InvalidArgument,
	ReasonInvalidFieldMask:       codes.InvalidArgument,
	ReasonImmutableField:         codes.InvalidArgument,
	ReasonInvalidPageToken:       codes.InvalidArgument,
	ReasonInvalidFilter:          codes.InvalidArgument,
	ReasonInvalidOrderBy:         codes.InvalidArgument,
	ReasonListingTooBroad:        codes.InvalidArgument,
	ReasonIdempotencyKeyMismatch: codes.InvalidArgument,
	ReasonReferenceNotFound:      codes.FailedPrecondition,
	ReasonReferenceDeleted:       codes.FailedPrecondition,
	ReasonOwnerMismatch:          codes.PermissionDenied,
	ReasonPermissionDenied:       codes.PermissionDenied,
	ReasonDependencyUnavailable:  codes.Unavailable,
	ReasonTransactionConflict:    codes.Aborted,
	ReasonRateLimited:            codes.ResourceExhausted,
}
