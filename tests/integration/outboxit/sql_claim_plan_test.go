// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package outboxit_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/tests/integration/internal/livebackend"

	outboxsql "github.com/altessa-s/go-atlas/reliability/outbox/storages/sqldb"
)

// staleClaimBound caps one ordered claim of staleClaimBatch events. The claim
// reads one index entry per candidate and takes about 10 ms for many short keys
// and 30 ms for a few deep keys, where it walks every queued event once. A plan
// that rescans the ordering index for each candidate took about a second on
// either backlog. The bound leaves a loaded machine room on both sides.
const staleClaimBound = 250 * time.Millisecond

// staleClaimBatch is the claim size of TestSQLOrderKeyClaimIgnoresStaleStatistics.
const staleClaimBatch = 256

// The last ANALYZE ran while the table held only delivered events, and a
// backlog arrived afterwards. Planned from those statistics, the predecessor
// check once became a nested-loop anti join that rescanned the whole ordering
// index for every candidate. The claim must stay index-driven per candidate.
//
// Not parallel: other tests sharing the server would distort the timing.
func TestSQLOrderKeyClaimIgnoresStaleStatistics(t *testing.T) {
	for _, tc := range []struct {
		name          string
		keys, backlog int
	}{
		{"many short keys", 6000, 24000},
		{"few deep keys", 3, 6000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, spec := range sqlSpecs() {
				if spec.dialect != outboxsql.DialectPostgres {
					continue
				}
				t.Run(spec.name, func(t *testing.T) {
					b := newSQLFixture(t, spec).sql
					ctx := t.Context()
					store, err := outboxsql.New(b.db, b.dialect, outboxsql.WithTableName(b.events), outboxsql.WithKeyOrder())
					require.NoError(t, err)
					require.NoError(t, store.EnsureSchema(ctx))

					// Freeze the statistics: autovacuum would refresh them on its own schedule.
					b.exec(t, "ALTER TABLE "+b.events+" SET (autovacuum_enabled = false)")
					insertSeries(t, b, "sent", "delivered", 20000, tc.keys)
					livebackend.Analyze(t, b.db, string(b.dialect), b.events)
					insertSeries(t, b, "pending", "queued", tc.backlog, tc.keys)

					start := time.Now()
					claimed, err := store.FetchUnprocessedEvents(ctx, staleClaimBatch)
					elapsed := time.Since(start)
					require.NoError(t, err)

					// Keys are spread so the first event of each key comes before
					// any second one: the claim takes the oldest heads in order.
					want := min(staleClaimBatch, tc.keys)
					require.Len(t, claimed, want)
					for i, ev := range claimed {
						require.Equal(t, seriesID("queued", i+1), ev.Id)
					}
					require.Less(t, elapsed, staleClaimBound, "claim of %d from %d queued events over %d keys", want, tc.backlog, tc.keys)
					t.Logf("claimed %d of %d queued events over %d keys in %s", want, tc.backlog, tc.keys, elapsed)
				})
			}
		})
	}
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
