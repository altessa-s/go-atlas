// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package tracing_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/slogtest"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/observability/tracing"
	"github.com/altessa-s/go-atlas/observability/tracing/adapters"
)

func logLine(t *testing.T, log func(context.Context, *slog.Logger)) (map[string]any, tracing.SpanContext) {
	t.Helper()
	provider := tracing.New(tracing.WithAdapter(adapters.NewMultiAdapter()))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.WithoutCancel(t.Context()))) })
	ctx, span := provider.Recorder("test").Start(t.Context(), "op")
	defer span.End()

	var out bytes.Buffer
	log(ctx, slog.New(tracing.LogHandler(slog.NewJSONHandler(&out, nil))))
	var line map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &line))
	return line, span.SpanContext()
}

func TestLogHandlerAddsTheSpanInContext(t *testing.T) {
	t.Parallel()
	line, sc := logLine(t, func(ctx context.Context, l *slog.Logger) { l.With("a", 1).InfoContext(ctx, "m", "b", 2) })
	require.Equal(t, sc.TraceID(), line["trace_id"])
	require.Equal(t, sc.SpanID(), line["span_id"])
	require.EqualValues(t, 1, line["a"])
	require.EqualValues(t, 2, line["b"])
}

func TestLogHandlerKeepsTheIDsOutOfGroups(t *testing.T) {
	t.Parallel()
	line, sc := logLine(t, func(ctx context.Context, l *slog.Logger) {
		l.With("a", 1).WithGroup("g").With("b", 2).WithGroup("h").InfoContext(ctx, "m", "c", 3)
	})
	require.Equal(t, sc.TraceID(), line["trace_id"])
	require.EqualValues(t, 1, line["a"])
	require.Equal(t, map[string]any{"b": float64(2), "h": map[string]any{"c": float64(3)}}, line["g"])
}

type mutatingHandler struct{ slog.Handler }

func (h mutatingHandler) WithGroup(name string) slog.Handler {
	return mutatingHandler{h.Handler.WithGroup(name)}
}

func (h mutatingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := h.Handler.WithAttrs(slices.Clone(attrs))
	clear(attrs)
	return mutatingHandler{next}
}

func TestLogHandlerReplaysGroupAttrsConcurrently(t *testing.T) {
	t.Parallel()
	provider := tracing.New(tracing.WithAdapter(adapters.NewMultiAdapter()))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.WithoutCancel(t.Context()))) })
	ctx, span := provider.Recorder("test").Start(t.Context(), "op")
	defer span.End()

	var out bytes.Buffer
	handler := mutatingHandler{slog.NewJSONHandler(&out, nil)}
	logger := slog.New(tracing.LogHandler(handler)).WithGroup("g").With("key", "original")
	const records = 16
	var wg sync.WaitGroup
	for range records {
		wg.Go(func() { logger.InfoContext(ctx, "m") })
	}
	wg.Wait()

	decoder := json.NewDecoder(&out)
	for range records {
		var line map[string]any
		require.NoError(t, decoder.Decode(&line))
		require.Equal(t, map[string]any{"key": "original"}, line["g"])
	}
}

func TestLogHandlerWithoutASpan(t *testing.T) {
	t.Parallel()
	line, _ := logLine(t, func(_ context.Context, l *slog.Logger) { l.WithGroup("g").Info("m", "a", 1) })
	require.NotContains(t, line, "trace_id")
	require.Equal(t, map[string]any{"a": float64(1)}, line["g"])
}

func TestLogHandlerFollowsTheHandlerContract(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	slogtest.Run(t, func(t *testing.T) slog.Handler {
		out.Reset()
		return tracing.LogHandler(slog.NewJSONHandler(&out, nil))
	}, func(t *testing.T) map[string]any {
		var line map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &line))
		return line
	})
}
