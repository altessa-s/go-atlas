// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package outboxit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/tests/integration/internal/livebackend"

	outboxsql "github.com/altessa-s/go-atlas/reliability/outbox/storages/sqldb"
)

const (
	planClaimBatch   = 256
	planClaimTimeout = 5 * time.Second
)

func TestPostgresOrderKeyClaimPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		keys, backlog int
		fresh         bool
	}{
		{"stale statistics/many short keys", 6000, 24000, false},
		{"stale statistics/few deep keys", 3, 6000, false},
		{"fresh statistics/few deep keys", 3, 6000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := sqlSpecs()[0]
			b := newSQLFixtureWithoutSchema(t, spec)
			cfg, err := pgx.ParseConfig(spec.DSN())
			require.NoError(t, err)
			trace := &pendingClaimTrace{}
			cfg.Tracer = trace
			db := stdlib.OpenDB(*cfg)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			store, err := outboxsql.New(db, b.dialect, outboxsql.WithTableName(b.events), outboxsql.WithKeyOrder())
			require.NoError(t, err)
			require.NoError(t, store.EnsureSchema(t.Context()))

			// Capture the production statement without changing the backlog or
			// duplicating the predecessor predicate in this test.
			ctx, cancel := context.WithTimeout(t.Context(), planClaimTimeout)
			defer cancel()
			events, err := store.FetchUnprocessedEvents(ctx, planClaimBatch)
			require.NoError(t, err)
			require.Empty(t, events)
			require.NotEmpty(t, trace.query)

			b.exec(t, "ALTER TABLE "+b.events+" SET (autovacuum_enabled = false)")
			insertSeries(t, b, "sent", "delivered", 20000, tc.keys)
			livebackend.Analyze(t, b.db, string(b.dialect), b.events)
			insertSeries(t, b, "pending", "queued", tc.backlog, tc.keys)
			if tc.fresh {
				livebackend.Analyze(t, b.db, string(b.dialect), b.events)
			}

			// Each candidate needs a few index pages and at most one heap page
			// for its nearest predecessor. Allow eight pages per candidate.
			candidates := planClaimBatch
			if tc.keys < planClaimBatch {
				candidates = tc.backlog
			}
			checkPredecessorPlan(t, b, trace, 8*candidates)

			ctx, cancelClaim := context.WithTimeout(t.Context(), planClaimTimeout)
			defer cancelClaim()
			claimed, err := store.FetchUnprocessedEvents(ctx, planClaimBatch)
			require.NoError(t, err)
			require.Len(t, claimed, min(planClaimBatch, tc.keys))
			for i, ev := range claimed {
				require.Equal(t, seriesID("queued", i+1), ev.Id)
			}
		})
	}
}

type pendingClaimTrace struct {
	query string
	args  []any
}

func (p *pendingClaimTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	// pgx's database/sql adapter can prepend query execution options.
	if p.query == "" && strings.HasPrefix(data.SQL, "SELECT ") && strings.HasSuffix(data.SQL, "FOR UPDATE SKIP LOCKED") && len(data.Args) >= 2 {
		args := data.Args[len(data.Args)-2:]
		if args[0] == "pending" {
			p.query, p.args = data.SQL, args
		}
	}
	return ctx
}

func (*pendingClaimTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type claimPlan struct {
	NodeType      string      `json:"Node Type"`
	SubplanName   string      `json:"Subplan Name"`
	Alias         string      `json:"Alias"`
	IndexName     string      `json:"Index Name"`
	ScanDirection string      `json:"Scan Direction"`
	SharedHits    int         `json:"Shared Hit Blocks"`
	SharedReads   int         `json:"Shared Read Blocks"`
	Plans         []claimPlan `json:"Plans"`
}

func (p *claimPlan) findSubplan(name string) *claimPlan {
	if p.SubplanName == name {
		return p
	}
	for i := range p.Plans {
		if subplan := p.Plans[i].findSubplan(name); subplan != nil {
			return subplan
		}
	}
	return nil
}

func (p *claimPlan) checkScans(t testing.TB) (scansEarlier bool) {
	t.Helper()
	require.NotContains(t, []string{"Seq Scan", "Bitmap Heap Scan"}, p.NodeType)
	scansEarlier = p.Alias == "earlier"
	for i := range p.Plans {
		scansEarlier = p.Plans[i].checkScans(t) || scansEarlier
	}
	return scansEarlier
}

func checkPredecessorPlan(t testing.TB, b *sqlBackend, trace *pendingClaimTrace, maxBuffers int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), planClaimTimeout)
	defer cancel()
	tx, err := b.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, "SET LOCAL jit = off")
	require.NoError(t, err)

	var raw []byte
	require.NoError(t, tx.QueryRowContext(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+trace.query, trace.args...).Scan(&raw))
	var result []struct{ Plan claimPlan }
	require.NoError(t, json.Unmarshal(raw, &result))
	require.Len(t, result, 1)
	// The nearest-predecessor probe is the first subplan. If the planner
	// pulls it up into a join, the expected subplan is absent.
	probe := result[0].Plan.findSubplan("SubPlan 1")
	require.NotNil(t, probe, "predecessor subplan missing: %s", raw)
	require.True(t, probe.checkScans(t), "first subplan must read the earlier event relation")
	buffers := probe.SharedHits + probe.SharedReads
	require.Positive(t, buffers, "the predecessor probe must execute")
	require.LessOrEqual(t, buffers, maxBuffers, "predecessor buffer accesses")
	t.Logf("predecessor buffer accesses: %d (limit %d)", buffers, maxBuffers)
}

// insertSeries inserts n events with the given status, one millisecond apart
// and oldest first, cycling through keys so each key's first event precedes
// every repeat. IDs come from seriesID with the prefix.
func insertSeries(t *testing.T, b *sqlBackend, status, prefix string, n, keys int) {
	t.Helper()
	// 7919 is prime, so i*7919 mod keys visits every key once per keys rows.
	b.exec(t, "INSERT INTO "+b.events+" (id, topic, order_key, payload, status, created_at, published_at)"+
		" SELECT '"+prefix+"-' || lpad(i::text, 6, '0'), 'topic-a'::bytea, convert_to('key-' || (i::bigint * 7919 % ?), 'UTF8'), NULL, ?,"+
		" now() - interval '1 day' + i * interval '1 millisecond', CASE WHEN ? = 'sent' THEN now() END"+
		" FROM generate_series(1, ?) AS i", keys, status, status, n)
}

// seriesID returns the ID insertSeries gives the i-th event (from 1) of prefix.
func seriesID(prefix string, i int) string {
	return fmt.Sprintf("%s-%06d", prefix, i)
}
