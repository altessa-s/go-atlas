// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/factory/transport/grpc/server"
	"github.com/altessa-s/go-atlas/observability/tracing"
	"github.com/altessa-s/go-atlas/observability/tracing/adapters"

	"google.golang.org/grpc"

	grpcconfig "github.com/altessa-s/go-atlas/config/grpc"
	observabilityconfig "github.com/altessa-s/go-atlas/config/observability"
	loggerfactory "github.com/altessa-s/go-atlas/factory/ext/slogx"
	grpc_testing "google.golang.org/grpc/interop/grpc_testing"
)

type loggingService struct {
	grpc_testing.UnimplementedTestServiceServer
	logger *slog.Logger
}

func (s *loggingService) Register(gs grpc.ServiceRegistrar, _ <-chan struct{}) {
	grpc_testing.RegisterTestServiceServer(gs, s)
}

func (s *loggingService) EmptyCall(ctx context.Context, _ *grpc_testing.Empty) (*grpc_testing.Empty, error) {
	s.logger.InfoContext(ctx, "order accepted", slog.Int("items", 2))
	return &grpc_testing.Empty{}, nil
}

// A line written by a handler carries the IDs of the call's span, so a log
// search by trace finds more than the access line.
func TestHandlerLogLinesCarryTheTrace(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logCfg := observabilityconfig.DefaultLogger()
	logCfg.OutputFormat, logCfg.Level = observabilityconfig.LogFormatJSON, observabilityconfig.LoggerLevelDebug
	logger, err := loggerfactory.New(&logCfg).WithOutput(&logs).WithEnableMasking().WithTraceContext().Build()
	require.NoError(t, err)

	exported := statusCapture{MultiAdapter: adapters.NewMultiAdapter(), spans: make(chan adapters.SpanData, 1)}
	tracer := tracing.New(tracing.WithAdapter(exported))
	enabled := grpcconfig.BaseInterceptor{Enabled: true}
	conn := startBuiltService(t, factory.New(&grpcconfig.Config{Interceptors: &grpcconfig.Interceptors{
		Tracing: &grpcconfig.TracingInterceptor{BaseInterceptor: enabled},
		Logger:  &grpcconfig.LoggerInterceptor{BaseInterceptor: enabled},
	}}).UseLogger(logger).UseTracer(tracer).WithInterceptors(), &loggingService{logger: logger})
	_, err = grpc_testing.NewTestServiceClient(conn).EmptyCall(t.Context(), &grpc_testing.Empty{})
	require.NoError(t, err)
	require.NoError(t, tracer.ForceFlush(t.Context()))
	span := <-exported.spans

	lines := map[string]map[string]any{}
	for line := range strings.Lines(logs.String()) {
		t.Log(strings.TrimSpace(line))
		var fields map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &fields))
		lines[fields["msg"].(string)] = fields
	}
	handler := lines["order accepted"]
	require.Equal(t, span.TraceID.String(), handler["trace_id"])
	require.Equal(t, span.SpanID.String(), handler["span_id"])
}
