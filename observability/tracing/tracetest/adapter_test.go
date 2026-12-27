// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package tracetest_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/observability/tracing"
	"github.com/altessa-s/go-atlas/observability/tracing/tracetest"
)

func TestAdapterKeepsExportedSpans(t *testing.T) {
	t.Parallel()
	exported := new(tracetest.Adapter)
	tracer := tracing.New(tracing.WithAdapter(exported))
	ctx, parent := tracer.Recorder("test").Start(t.Context(), "parent")
	_, child := tracer.Recorder("test").Start(ctx, "child")
	child.End()
	parent.End()
	require.NoError(t, tracer.ForceFlush(t.Context()))

	spans := exported.Spans()
	require.Len(t, spans, 2)
	require.Equal(t, "child", spans[0].Name)
	require.Equal(t, spans[1].SpanID, spans[0].ParentID)
	spans[0].Name = "changed"
	require.Equal(t, "child", exported.Spans()[0].Name, "Spans returns a copy")
	require.NoError(t, tracer.Shutdown(t.Context()))
}
