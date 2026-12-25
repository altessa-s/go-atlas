// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package postgresit_test

import (
	"cmp"
	"context"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas-core/types/redacted"
	"github.com/altessa-s/go-atlas/observability/tracing"
	"github.com/altessa-s/go-atlas/observability/tracing/adapters"
	"github.com/altessa-s/go-atlas/store/postgres"
)

// statementTrace keeps the statements and arguments of a pool.
type statementTrace struct {
	mu         sync.Mutex
	statements []pgx.TraceQueryStartData
}

func (s *statementTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statements = append(s.statements, data)
	return ctx
}

func (*statementTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A query tracer sees every statement of the pool with its arguments, the
// transaction boundaries included, and leaves the spans of WithTracer alone.
func TestQueryTracerOption(t *testing.T) {
	t.Parallel()
	dsn := cmp.Or(os.Getenv("POSTGRES_DSN"), "postgres://atlas:atlas@127.0.0.1:15432/atlas?sslmode=disable")
	exported, trace := &spanSink{spans: make(chan adapters.SpanData, 32)}, new(statementTrace)
	tracer := tracing.New(tracing.WithAdapter(exported))
	t.Cleanup(func() { _ = tracer.Shutdown(context.Background()) })
	db, err := postgres.Open(t.Context(), redacted.RedactedString(dsn), postgres.WithTracer(tracer), postgres.WithQueryTracer(trace))
	if err != nil {
		t.Skipf("PostgreSQL is unreachable: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx, span := tracer.Recorder("test").Start(t.Context(), "request")
	parentID := span.SpanContext().SpanID()
	require.NoError(t, postgres.WithTransaction(ctx, db, func(ctx context.Context) error {
		var got int
		if err := postgres.Queryer(ctx, db).QueryRowContext(ctx, "SELECT $1::int", 7).Scan(&got); err != nil {
			return err
		}
		require.Equal(t, 7, got)
		return nil
	}))
	span.End()
	require.NoError(t, tracer.ForceFlush(t.Context()))

	var seen []string
	for _, s := range trace.statements {
		seen = append(seen, s.SQL)
		if s.SQL == "SELECT $1::int" {
			require.Equal(t, 7, s.Args[len(s.Args)-1])
		}
	}
	t.Log(seen)
	require.Contains(t, seen, "SELECT $1::int")
	require.Contains(t, seen, "commit")

	var foundSelect bool
	for len(exported.spans) > 0 {
		sp := <-exported.spans
		if sp.Kind == adapters.SpanKindClient && sp.Name == "SELECT" {
			require.Equal(t, parentID, sp.ParentID.String())
			foundSelect = true
		}
	}
	require.True(t, foundSelect, "expected a SELECT client span")
}
