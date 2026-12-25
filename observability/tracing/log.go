// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package tracing

import (
	"context"
	"log/slog"
	"slices"
)

// Attribute keys [LogHandler] adds, as OpenTelemetry names them for logs
// that are not exported through OTLP.
const (
	LogKeyTraceID = "trace_id"
	LogKeySpanID  = "span_id"
)

// LogHandler returns a [slog.Handler] that adds the trace and span ID of the
// span in the record's context to the record and passes it to next. Only the
// Context variants of the slog functions hand over a context. A record logged
// outside a span passes unchanged. The two attributes stay at the top level
// when the logger has open groups.
//
// Example:
//
//	logger := slog.New(tracing.LogHandler(slog.NewJSONHandler(os.Stdout, nil)))
//	logger.InfoContext(ctx, "order accepted") // carries trace_id and span_id
func LogHandler(next slog.Handler) slog.Handler { return &logHandler{next: next} }

type logHandler struct {
	next slog.Handler
	// root is next before its first group and applied what it received since,
	// so the IDs can go in front of the group. Both are unset without a group.
	root    slog.Handler
	applied []func(slog.Handler) slog.Handler
}

func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	sc := SpanContextFromContext(ctx)
	if sc == nil || !sc.IsValid() {
		return h.next.Handle(ctx, r)
	}
	ids := []slog.Attr{slog.String(LogKeyTraceID, sc.TraceID()), slog.String(LogKeySpanID, sc.SpanID())}
	if h.root == nil {
		r = r.Clone()
		r.AddAttrs(ids...)
		return h.next.Handle(ctx, r)
	}
	next := h.root.WithAttrs(ids)
	for _, apply := range h.applied {
		next = apply(next)
	}
	return next.Handle(ctx, r)
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	// Each handler owns the slice it receives, including on the first call.
	saved := slices.Clone(attrs)
	return h.with(h.root, func(next slog.Handler) slog.Handler { return next.WithAttrs(slices.Clone(saved)) })
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	root := h.root
	if root == nil {
		root = h.next
	}
	return h.with(root, func(next slog.Handler) slog.Handler { return next.WithGroup(name) })
}

func (h *logHandler) with(root slog.Handler, apply func(slog.Handler) slog.Handler) *logHandler {
	out := &logHandler{next: apply(h.next), root: root}
	if root != nil {
		out.applied = append(slices.Clip(h.applied), apply)
	}
	return out
}
