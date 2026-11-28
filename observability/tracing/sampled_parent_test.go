// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package tracing_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/observability/tracing"
	"github.com/altessa-s/go-atlas/observability/tracing/adapters"
	"github.com/altessa-s/go-atlas/observability/tracing/sampler"
)

func TestWithSampledParent(t *testing.T) {
	t.Parallel()
	a := &captureAdapter{MultiAdapter: adapters.NewMultiAdapter()}
	tr := tracing.New(tracing.WithAdapter(a), tracing.WithSampler(sampler.AlwaysOn()))
	t.Cleanup(func() { require.NoError(t, tr.Shutdown(context.Background())) })
	rec := tr.Recorder("test")

	ctx, orphan := rec.Start(t.Context(), "orphan", tracing.WithSampledParent())
	require.False(t, orphan.IsRecording(), "no parent")
	require.Equal(t, t.Context(), ctx, "the context is returned unchanged")
	orphan.End()

	parentCtx, parent := rec.Start(t.Context(), "parent")
	require.True(t, parent.IsRecording())
	childCtx, child := rec.Start(parentCtx, "child", tracing.WithSampledParent(), tracing.WithSpanKind(tracing.SpanKindClient))
	require.True(t, child.IsRecording(), "a sampled parent")
	require.Equal(t, parent.SpanContext().TraceID(), child.SpanContext().TraceID())
	require.NotEqual(t, parentCtx, childCtx)
	child.End()
	parent.End()

	t.Run("unsampled local parent", func(t *testing.T) {
		recordOnly := tracing.New(tracing.WithAdapter(adapters.NewMultiAdapter()), tracing.WithSampler(recordOnlySampler{}))
		t.Cleanup(func() { require.NoError(t, recordOnly.Shutdown(context.Background())) })
		unsampledCtx, unsampled := recordOnly.Recorder("test").Start(t.Context(), "unsampled")
		defer unsampled.End()
		require.True(t, unsampled.IsRecording())
		require.True(t, unsampled.SpanContext().IsValid())
		require.False(t, unsampled.SpanContext().IsSampled())
		gotCtx, child := rec.Start(unsampledCtx, "child", tracing.WithSampledParent())
		require.False(t, child.IsRecording())
		require.Same(t, unsampledCtx, gotCtx)
		require.False(t, child.SpanContext().IsValid())
	})

	traceID, spanID := [16]byte{1, 2, 3}, [8]byte{4, 5, 6}
	remoteCtx := tracing.ContextWithSpanContext(t.Context(), tracing.NewRemoteSpanContext(traceID, spanID, tracing.FlagsSampled))
	_, remote := rec.Start(remoteCtx, "remote child", tracing.WithSampledParent())
	require.True(t, remote.IsRecording(), "a sampled remote parent")
	require.Equal(t, tracing.SpanContextFromContext(remoteCtx).TraceID(), remote.SpanContext().TraceID())
	remote.End()
	t.Run("unsampled remote parent", func(t *testing.T) {
		unsampledCtx := tracing.ContextWithSpanContext(t.Context(), tracing.NewRemoteSpanContext(traceID, spanID, 0))
		gotCtx, child := rec.Start(unsampledCtx, "child", tracing.WithSampledParent())
		require.False(t, child.IsRecording())
		require.Same(t, unsampledCtx, gotCtx)
		require.False(t, child.SpanContext().IsValid())
	})

	_, root := rec.Start(t.Context(), "root")
	require.True(t, root.IsRecording(), "without the option a span may start a trace")
	root.End()

	require.NoError(t, tr.ForceFlush(t.Context()))
	a.mu.Lock()
	defer a.mu.Unlock()
	names := make([]string, 0, len(a.spans))
	for _, s := range a.spans {
		names = append(names, s.Name)
	}
	require.ElementsMatch(t, []string{"child", "parent", "remote child", "root"}, names)
}

type foreignSampledParent struct {
	tracing.SpanContext
	traceID string
	spanID  string
}

func (p foreignSampledParent) TraceID() string { return p.traceID }
func (p foreignSampledParent) SpanID() string  { return p.spanID }

func TestWithSampledParentRejectsInvalidParentIDs(t *testing.T) {
	t.Parallel()
	tr := tracing.New(tracing.WithAdapter(adapters.NewMultiAdapter()))
	t.Cleanup(func() { require.NoError(t, tr.Shutdown(context.Background())) })
	rec := tr.Recorder("test")
	valid := tracing.NewRemoteSpanContext([16]byte{1}, [8]byte{1}, tracing.FlagsSampled)

	for _, tc := range []struct {
		name    string
		traceID string
		spanID  string
	}{
		{name: "malformed trace ID", traceID: "invalid", spanID: valid.SpanID()},
		{name: "zero span ID", traceID: valid.TraceID(), spanID: "0000000000000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tracing.ContextWithSpanContext(t.Context(), foreignSampledParent{
				SpanContext: valid,
				traceID:     tc.traceID,
				spanID:      tc.spanID,
			})
			gotCtx, child := rec.Start(ctx, "child", tracing.WithSampledParent())
			defer child.End()
			require.False(t, child.IsRecording())
			require.Same(t, ctx, gotCtx)
			require.False(t, child.SpanContext().IsValid())
		})
	}
}
