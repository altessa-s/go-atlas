// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package logger

import (
	"log/slog"
	"regexp"

	"github.com/altessa-s/go-atlas-core/time/timeformat"
	"github.com/altessa-s/go-atlas/transport/http/server/middlewares/defaults"
)

// Use defaults package for optgen code generation
var _ = defaults.IgnorePatterns

//go:generate go tool optgen generate --type=options

// BodyRedactFunc is called to redact sensitive data from request/response body
// content before it is written to logs. It receives the raw body string and
// must return the redacted version. Applied only when [WithLogRequest] or
// [WithLogResponse] is enabled. Configure with [WithBodyRedactor].
type BodyRedactFunc func(body string) string

// DefaultRedactedBodyPlaceholder replaces a request/response body when body
// logging is enabled but no [WithBodyRedactor] was configured. It keeps raw
// bodies (which may carry credentials or PII) out of logs by default while
// still signaling that body logging is active but unredacted.
const DefaultRedactedBodyPlaceholder = "[REDACTED: configure logger.WithBodyRedactor to log body content]"

// redactAllBody is the safe default body redactor installed when body logging is
// enabled without an explicit [WithBodyRedactor]. It discards the body entirely.
func redactAllBody(string) string { return DefaultRedactedBodyPlaceholder }

// options holds configuration for the logger middleware.
type options struct {
	timeFormat  timeformat.Format `optgen:"default=timeformat.RFC3339"`
	logResponse bool
	logRequest  bool
	// logClientDetails includes client addresses, User-Agent, Host, and the route template.
	logClientDetails    bool `optval:"param"`
	ignorePaths         []string
	ignorePatterns      []*regexp.Regexp `optgen:"default=defaults.IgnorePatterns"`
	ignoreMethods       []string         `optgen:"mod=upper"`
	logResponseCodes    []int
	ignoreResponseCodes []int
	// contextLogger enables storing enriched logger in context.
	// Handlers can retrieve it via slogx.FromContext(ctx).
	// If nil, context injection is disabled (default behavior).
	contextLogger *slog.Logger   `optgen:"default=nil"`
	bodyRedactor  BodyRedactFunc `optgen:"default=nil"`
	// WithLogQuery logs a fixed redaction marker in http.query when a query is present.
	logQuery bool
	// maxPathLength caps, in bytes, the route template logged as http.target. A longer
	// path is truncated and marked with [TruncationSuffix]. Values below 1 are
	// ignored.
	maxPathLength int `optcheck:"min=1" optgen:"default=DefaultMaxPathLength,onfail=skip"`
	// maxUserAgentLength caps, in bytes, the logged User-Agent. A longer value
	// is truncated and marked with [TruncationSuffix]. Values below 1 are
	// ignored.
	maxUserAgentLength int `optcheck:"min=1" optgen:"default=DefaultMaxUserAgentLength,onfail=skip"`
}

// Length caps for request log fields.
const (
	// DefaultMaxPathLength is the default cap, in bytes, of the logged route template.
	DefaultMaxPathLength = 2048
	// DefaultMaxUserAgentLength is the default cap, in bytes, of the logged
	// User-Agent.
	DefaultMaxUserAgentLength = 512
)

// TruncationSuffix marks a logged value that was cut to its length cap; it
// counts toward the cap.
const TruncationSuffix = "..."

// RedactedQueryValue is the marker logged when a query string is present and
// [WithLogQuery] is enabled.
const RedactedQueryValue = "REDACTED"

// WithRedactQueryParams is retained for compatibility. All query strings are
// fully redacted when [WithLogQuery] is enabled.
func WithRedactQueryParams(...string) Option {
	return func(*options) {}
}
