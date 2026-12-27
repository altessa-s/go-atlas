// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package propagation

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/observability/tracing"
)

func TestHeaderCarrier(t *testing.T) {
	h := make(HeaderCarrier)
	h.Set("traceparent", "value")
	require.Equal(t, "value", h.Get("traceparent"))
	require.Len(t, h.Keys(), 1)
}

func TestHeaderCarrier_FromHTTP(t *testing.T) {
	h := http.Header{}
	h.Set("Traceparent", "00-abc-def-01")
	carrier := HeaderCarrier(h)
	require.Equal(t, "00-abc-def-01", carrier.Get("traceparent"))
}

func TestMapCarrier(t *testing.T) {
	m := MapCarrier{}
	m.Set("key", "value")
	require.Equal(t, "value", m.Get("key"))
	require.Empty(t, m.Get("missing"))
	require.Len(t, m.Keys(), 1)
}

func TestTraceContext_Fields(t *testing.T) {
	tc := NewTraceContext()
	fields := tc.Fields()
	require.True(t, slices.Contains(fields, "traceparent"), "Fields should contain traceparent")
	require.True(t, slices.Contains(fields, "tracestate"), "Fields should contain tracestate")
}

func TestParseTraceParent(t *testing.T) {
	tests := []struct {
		name    string
		header  string
		wantOK  bool
		sampled bool
	}{
		{
			"valid sampled",
			"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
			true, true,
		},
		{
			"valid not sampled",
			"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-00",
			true, false,
		},
		{
			"with spaces",
			"  00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01  ",
			true, true,
		},
		{
			"uppercase",
			"00-0AF7651916CD43DD8448EB211C80319C-B7AD6B7169203331-01",
			true, true,
		},
		{"empty", "", false, false},
		{"invalid format", "not-a-traceparent", false, false},
		{"invalid version ff", "ff-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01", false, false},
		{"all-zero trace ID", "00-00000000000000000000000000000000-b7ad6b7169203331-01", false, false},
		{"all-zero span ID", "00-0af7651916cd43dd8448eb211c80319c-0000000000000000-01", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sc, ok := parseTraceParent(tt.header)
			require.Equal(t, tt.wantOK, ok)
			if ok {
				require.Equal(t, tt.sampled, sc.traceFlags&0x01 == 0x01)
			}
		})
	}
}

func TestTraceContext_ExtractInject_RoundTrip(t *testing.T) {
	tc := NewTraceContext()
	carrier := MapCarrier{}
	carrier.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")

	ctx := tc.Extract(t.Context(), carrier)
	remote := RemoteSpanContextFromContext(ctx)
	require.NotNil(t, remote, "expected remote span context")
	require.True(t, remote.IsValid(), "expected valid")
	require.True(t, remote.IsSampled(), "expected sampled")
	require.True(t, remote.IsRemote(), "expected remote")
	require.Equal(t, "0af7651916cd43dd8448eb211c80319c", remote.TraceID())
	require.Equal(t, "b7ad6b7169203331", remote.SpanID())
}

func TestTraceContext_Extract_Empty(t *testing.T) {
	tc := NewTraceContext()
	ctx := tc.Extract(t.Context(), MapCarrier{})
	require.Nil(t, RemoteSpanContextFromContext(ctx), "expected nil remote span context for empty carrier")
}

func TestTraceContext_Extract_WithTracestate(t *testing.T) {
	tc := NewTraceContext()
	carrier := MapCarrier{
		"traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
		"tracestate":  "congo=t61rcWkgMzE",
	}
	ctx := tc.Extract(t.Context(), carrier)
	remote := RemoteSpanContextFromContext(ctx)
	require.NotNil(t, remote, "expected remote span context")
	require.Equal(t, "congo=t61rcWkgMzE", remote.TraceState())
}

func TestCompositePropagator(t *testing.T) {
	tc := NewTraceContext()
	comp := NewCompositePropagator(tc)

	carrier := MapCarrier{
		"traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
	}
	ctx := comp.Extract(t.Context(), carrier)
	require.NotNil(t, RemoteSpanContextFromContext(ctx), "expected remote span context from composite")
	require.NotEmpty(t, comp.Fields(), "Fields should not be empty")
}

func TestRemoteSpanContext_TraceFlags(t *testing.T) {
	tc := NewTraceContext()
	carrier := MapCarrier{
		"traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
	}
	ctx := tc.Extract(t.Context(), carrier)
	remote := RemoteSpanContextFromContext(ctx)
	require.Equal(t, tracing.TraceFlags(0x01), remote.TraceFlags())
}

func TestTraceContext_TracestateValidationAndBounds(t *testing.T) {
	t.Parallel()

	const validParent = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"

	var manyMembers []string
	for i := range 33 {
		manyMembers = append(manyMembers, fmt.Sprintf("v%d=1", i))
	}
	var longValid []string
	for i := range 10 {
		longValid = append(longValid, fmt.Sprintf("vendor%d=%s", i, strings.Repeat("x", 60)))
	}

	tests := []struct {
		name       string
		tracestate string
		wantEmpty  bool
		wantExact  string
	}{
		{
			name:       "64 KiB single member dropped",
			tracestate: "vendor=" + strings.Repeat("a", 64*1024),
			wantEmpty:  true,
		},
		{
			name:       "malformed member without equals",
			tracestate: "not-a-member",
			wantEmpty:  true,
		},
		{
			name:       "uppercase key rejected",
			tracestate: "Vendor=1",
			wantEmpty:  true,
		},
		{
			name:       "duplicate keys rejected",
			tracestate: "congo=1,congo=2",
			wantEmpty:  true,
		},
		{
			name:       "valid multi-tenant and OWS normalized",
			tracestate: "  congo=t61rcWkgMzE , , 1a@rojo=00f067aa0ba902b7\t",
			wantExact:  "congo=t61rcWkgMzE,1a@rojo=00f067aa0ba902b7",
		},
		{
			name:       "more than 32 members bounded",
			tracestate: strings.Join(manyMembers, ","),
		},
		{
			name:       "exceeding 512 chars bounded",
			tracestate: strings.Join(longValid, ","),
		},
	}

	tc := NewTraceContext()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := tc.Extract(t.Context(), MapCarrier{
				"traceparent": validParent,
				"tracestate":  tt.tracestate,
			})
			remote := RemoteSpanContextFromContext(ctx)
			require.NotNil(t, remote, "traceparent must remain valid regardless of tracestate")
			got := remote.TraceState()
			require.LessOrEqual(t, len(got), 512)
			if got != "" {
				require.LessOrEqual(t, strings.Count(got, ",")+1, 32)
			}
			if tt.wantEmpty {
				require.Empty(t, got)
			}
			if tt.wantExact != "" {
				require.Equal(t, tt.wantExact, got)
			}
		})
	}
}

type minimalCarrier map[string]string

func (c minimalCarrier) Get(key string) string { return c[key] }
func (c minimalCarrier) Set(key, val string)   { c[key] = val }
func (c minimalCarrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	return keys
}

func TestTraceContext_InjectClearsRejectedTracestateOnReusedCarrier(t *testing.T) {
	t.Parallel()

	const validParent = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	rejectedStates := []struct {
		name  string
		value string
	}{
		{name: "oversized", value: "vendor=" + strings.Repeat("a", 64*1024)},
		{name: "malformed", value: "not-a-valid-member"},
		{name: "duplicate_key", value: "congo=1,congo=2"},
	}

	tc := NewTraceContext()
	for _, rs := range rejectedStates {
		t.Run(rs.name, func(t *testing.T) {
			t.Parallel()

			mc := MapCarrier{
				"traceparent": validParent,
				"tracestate":  rs.value,
			}
			ctx := tc.Extract(t.Context(), mc)
			tc.Inject(ctx, mc)
			_, exists := mc["tracestate"]
			require.False(t, exists, "MapCarrier must remove rejected tracestate key")

			hdr := http.Header{}
			hdr.Set("Traceparent", validParent)
			hdr.Set("Tracestate", rs.value)
			hc := HeaderCarrier(hdr)
			ctx = tc.Extract(t.Context(), hc)
			tc.Inject(ctx, hc)
			require.Empty(t, hdr.Values("Tracestate"), "HeaderCarrier must remove rejected Tracestate header")

			minC := minimalCarrier{
				"traceparent": validParent,
				"tracestate":  rs.value,
			}
			ctx = tc.Extract(t.Context(), minC)
			tc.Inject(ctx, minC)
			require.Empty(t, minC.Get("tracestate"), "TextMapCarrier without Del must overwrite rejected tracestate")
		})
	}
}

func TestTraceContext_ExtractCombinesMultipleHTTPTracestateHeaders(t *testing.T) {
	t.Parallel()

	const validParent = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	tc := NewTraceContext()

	t.Run("combines_valid_lines_in_wire_order", func(t *testing.T) {
		t.Parallel()
		hdr := http.Header{}
		hdr.Set("Traceparent", validParent)
		hdr.Add("Tracestate", "rojo=00f067aa0ba902b7")
		hdr.Add("Tracestate", "congo=t61rcWkgMzE")

		ctx := tc.Extract(t.Context(), HeaderCarrier(hdr))
		remote := RemoteSpanContextFromContext(ctx)
		require.NotNil(t, remote)
		require.Equal(t, "rojo=00f067aa0ba902b7,congo=t61rcWkgMzE", remote.TraceState())
	})

	t.Run("rejects_duplicate_keys_across_lines", func(t *testing.T) {
		t.Parallel()
		hdr := http.Header{}
		hdr.Set("Traceparent", validParent)
		hdr.Add("Tracestate", "congo=1")
		hdr.Add("Tracestate", "congo=2")

		ctx := tc.Extract(t.Context(), HeaderCarrier(hdr))
		remote := RemoteSpanContextFromContext(ctx)
		require.NotNil(t, remote)
		require.Empty(t, remote.TraceState())
	})

	t.Run("rejects_malformed_second_line", func(t *testing.T) {
		t.Parallel()
		hdr := http.Header{}
		hdr.Set("Traceparent", validParent)
		hdr.Add("Tracestate", "congo=1")
		hdr.Add("Tracestate", "InvalidKey=2")

		ctx := tc.Extract(t.Context(), HeaderCarrier(hdr))
		remote := RemoteSpanContextFromContext(ctx)
		require.NotNil(t, remote)
		require.Empty(t, remote.TraceState())
	})

	t.Run("rejects_oversized_combined_lines", func(t *testing.T) {
		t.Parallel()
		hdr := http.Header{}
		hdr.Set("Traceparent", validParent)
		for i := range 20 {
			hdr.Add("Tracestate", fmt.Sprintf("v%d=%s", i, strings.Repeat("x", 250)))
		}

		ctx := tc.Extract(t.Context(), HeaderCarrier(hdr))
		remote := RemoteSpanContextFromContext(ctx)
		require.NotNil(t, remote)
		require.Empty(t, remote.TraceState())
	})
}

func TestTraceContextHeaders(t *testing.T) {
	t.Parallel()
	var nilContext context.Context
	require.Nil(t, TraceContextHeaders(nilContext), "nil context")
	require.Nil(t, TraceContextHeaders(t.Context()), "no span context")
	require.Nil(t, TraceContextHeaders(tracing.ContextWithSpanContext(t.Context(), nil)), "nil span context")
	require.Nil(t, TraceContextHeaders(tracing.ContextWithSpanContext(t.Context(), &RemoteSpanContext{})), "invalid span context")

	const sampled = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	withState := MapCarrier{"traceparent": sampled, "tracestate": "vendor=value"}
	tc := NewTraceContext()
	require.Equal(t, withState, TraceContextHeaders(tc.Extract(t.Context(), withState)))

	const unsampled = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-00"
	withoutState := MapCarrier{"traceparent": unsampled}
	require.Equal(t, withoutState, TraceContextHeaders(tc.Extract(t.Context(), withoutState)))
}

type singleContextReadSpan struct {
	tracing.Span
	first tracing.SpanContext
}

func (s *singleContextReadSpan) SpanContext() tracing.SpanContext {
	sc := s.first
	s.first = nil
	return sc
}

func TestTraceContextHeadersUsesOneSpanContext(t *testing.T) {
	t.Parallel()
	want := MapCarrier{"traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}
	ctx := NewTraceContext().Extract(t.Context(), want)
	span := &singleContextReadSpan{first: tracing.SpanContextFromContext(ctx)}
	require.Equal(t, want, TraceContextHeaders(tracing.ContextWithSpan(t.Context(), span)))
}
