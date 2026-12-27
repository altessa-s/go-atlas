// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package tracetest

import (
	"context"
	"slices"
	"sync"

	"github.com/altessa-s/go-atlas/observability/tracing/adapters"
)

var _ adapters.Adapter = (*Adapter)(nil)

// Adapter keeps the spans a tracer exports. The zero value is ready to use.
// It is safe for concurrent use.
type Adapter struct {
	adapters.MultiAdapter
	mu    sync.Mutex
	spans []adapters.SpanData
}

// ExportSpans keeps spans and accepts all of them.
func (a *Adapter) ExportSpans(_ context.Context, spans []adapters.SpanData) (adapters.ExportResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.spans = append(a.spans, spans...)
	return adapters.ExportResult{Accepted: len(spans)}, nil
}

// Spans returns a copy of the spans exported so far, in export order. The
// tracer exports in batches, so flush it first.
func (a *Adapter) Spans() []adapters.SpanData {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.spans)
}
