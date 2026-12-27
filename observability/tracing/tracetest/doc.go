// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

// Package tracetest provides an in-memory tracing adapter for tests that assert on exported spans.
//
// Example:
//
//	exported := new(tracetest.Adapter)
//	tracer := tracing.New(tracing.WithAdapter(exported))
//	// run the code under test with tracer
//	require.NoError(t, tracer.ForceFlush(ctx))
//	require.Equal(t, "order create", exported.Spans()[0].Name)
package tracetest
