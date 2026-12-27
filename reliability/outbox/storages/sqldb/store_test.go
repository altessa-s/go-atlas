// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package sqldb_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers"
	"github.com/altessa-s/go-atlas/reliability/outbox"
	"github.com/altessa-s/go-atlas/reliability/outbox/storages/sqldb"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

var errBoom = errors.New("boom")

var numberedParamRE = regexp.MustCompile(`\$\d+`)

func ok(string, []any) testhelpers.FakeSQLReply { return testhelpers.FakeSQLReply{Affected: 1} }

// readyRows serves rows to the pending half of the claim query only, so the
// failed half finds nothing.
func readyRows(rows [][]driver.Value, affected int64) func(string, []any) testhelpers.FakeSQLReply {
	return func(q string, args []any) testhelpers.FakeSQLReply {
		if !strings.HasPrefix(q, "SELECT") {
			return testhelpers.FakeSQLReply{Affected: affected}
		}
		reply := testhelpers.FakeSQLReply{Columns: []string{"id", "topic", "order_key", "payload", "attempts", "error", "c", "p", "l", "e", "seq"}}
		if args[0] == string(outbox.StatusPending) {
			reply.Rows = rows
		}
		return reply
	}
}

func newStore(t *testing.T, d sqldb.Dialect, respond func(string, []any) testhelpers.FakeSQLReply) (*sqldb.Store, *sql.DB, *testhelpers.FakeSQL) {
	t.Helper()
	db, fake := testhelpers.NewFakeSQL(t, respond)
	store, err := sqldb.New(db, d)
	require.NoError(t, err)
	return store, db, fake
}

func pending(id string) outbox.Event {
	return outbox.Event{Id: id, Key: "orders.created", Status: outbox.StatusPending, CreatedAt: time.Now()}
}

func TestNewValidation(t *testing.T) {
	t.Parallel()
	db, _ := testhelpers.NewFakeSQL(t, ok)

	_, err := sqldb.New(nil, sqldb.DialectPostgres)
	require.Error(t, err)
	_, err = sqldb.New(db, "oracle")
	require.ErrorIs(t, err, sqldb.ErrUnsupportedDialect)
	for _, name := range []string{"t; DROP TABLE x", "a.b.c", "1events", "ev ents", strings.Repeat("t", 64)} {
		_, err = sqldb.New(db, sqldb.DialectPostgres, sqldb.WithTableName(name))
		require.ErrorIs(t, err, sqldb.ErrInvalidTableName, name)
	}
	_, err = sqldb.New(db, sqldb.DialectMySQL, sqldb.WithTableName("app.events"))
	require.NoError(t, err)
}

func TestNewDoesNoIO(t *testing.T) {
	t.Parallel()
	for _, d := range []sqldb.Dialect{sqldb.DialectPostgres, sqldb.DialectMySQL} {
		_, _, fake := newStore(t, d, ok)
		require.Empty(t, fake.Calls(), d)
	}
}

func TestEnsureSchema(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		dialect sqldb.Dialect
		indexes int
		locked  bool // PostgreSQL: one transaction under an advisory lock
	}{
		{sqldb.DialectPostgres, 4, true},
		{sqldb.DialectMySQL, 0, false},
	} {
		t.Run(string(tc.dialect), func(t *testing.T) {
			t.Parallel()
			store, _, fake := newStore(t, tc.dialect, ok)
			require.NoError(t, store.EnsureSchema(t.Context()))
			calls := fake.Calls()
			if tc.locked {
				require.Equal(t, "SELECT pg_advisory_xact_lock($1)", calls[0].Query)
				calls = calls[1:]
				require.Equal(t, 1, fake.Commits())
			}
			require.Len(t, calls, 1+tc.indexes)
			require.Contains(t, calls[0].Query, "CREATE TABLE IF NOT EXISTS")
			require.Regexp(t, `payload\s+\w+\s+NULL`, calls[0].Query, "nil payloads are valid")
			for _, c := range calls {
				require.Equal(t, tc.locked, c.InTx, c.Query)
				require.NotContains(t, c.Query, "_order_key_idx")
			}
			for _, c := range calls[1:] {
				require.Contains(t, c.Query, "CREATE INDEX IF NOT EXISTS")
			}

			n := len(fake.Calls())
			require.NoError(t, store.EnsureSchema(t.Context()), "the DDL is idempotent")
			require.Equal(t, fake.Calls()[:n], fake.Calls()[n:], "a second run issues the same statements")
		})
	}

	store, _, _ := newStore(t, sqldb.DialectPostgres, func(string, []any) testhelpers.FakeSQLReply { return testhelpers.FakeSQLReply{Err: errBoom} })
	require.ErrorIs(t, store.EnsureSchema(t.Context()), errBoom)
}

func TestSaveEventsTransactions(t *testing.T) {
	t.Parallel()
	store, db, fake := newStore(t, sqldb.DialectPostgres, ok)
	ctx := t.Context()

	require.NoError(t, store.SaveEvents(ctx, pending("e1")))
	require.False(t, fake.Calls()[0].InTx, "a single INSERT needs no transaction of its own")

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, store.SaveEvents(sqldb.WithTx(ctx, tx), pending("e2")))
	require.NoError(t, tx.Commit())
	calls := fake.Calls()
	require.True(t, calls[len(calls)-1].InTx, "SaveEvents must run on the caller's transaction")

	// More rows than one INSERT holds: still all-or-nothing.
	big := make([]outbox.Event, 501)
	for i := range big {
		big[i] = pending("b" + string(rune('a'+i%26)) + strings.Repeat("x", i/26))
	}
	commits := fake.Commits()
	require.NoError(t, store.SaveEvents(ctx, big...))
	calls = fake.Calls()
	require.True(t, calls[len(calls)-1].InTx)
	require.True(t, calls[len(calls)-2].InTx)
	require.Equal(t, commits+1, fake.Commits())
}

func TestPlaceholdersAndMySQLTimeBinding(t *testing.T) {
	t.Parallel()
	for _, d := range []sqldb.Dialect{sqldb.DialectPostgres, sqldb.DialectMySQL} {
		t.Run(string(d), func(t *testing.T) {
			t.Parallel()
			store, _, fake := newStore(t, d, ok)
			ctx := t.Context()
			ev := pending("e1")
			ev.ExpiresAt = time.Now().Add(time.Hour)
			require.NoError(t, store.SaveEvents(ctx, ev))
			require.NoError(t, store.UnlockStuckEvents(ctx, time.Minute))
			require.NoError(t, store.DeleteProcessedEvents(ctx, time.Hour))
			_, err := store.ExpireEvents(ctx)
			require.NoError(t, err)
			failed := ev
			failed.Status, failed.LockToken, failed.RetryAfter = outbox.StatusFailed, "tok", time.Second
			require.NoError(t, store.UpdateEvents(ctx, failed))

			for _, c := range fake.Calls() {
				if d == sqldb.DialectPostgres {
					require.NotContains(t, c.Query, "?", c.Query)
					require.Len(t, numberedParamRE.FindAllString(c.Query, -1), len(c.Args), c.Query)
					continue
				}
				require.Equal(t, strings.Count(c.Query, "?"), len(c.Args), c.Query)
				for _, a := range c.Args {
					_, isTime := a.(time.Time)
					require.False(t, isTime, "MySQL must never receive a time.Time the driver could shift: %s", c.Query)
				}
				require.NotContains(t, c.Query, "NOW()", "MySQL clock reads must be UTC_TIMESTAMP")
			}
		})
	}
}

func TestFetchLocksInOneTransaction(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 1, 2, 3, 4, 5, 600000000, time.UTC)
	store, _, fake := newStore(t, sqldb.DialectMySQL, readyRows([][]driver.Value{
		{[]byte("e1"), []byte("k1"), []byte("k1"), nil, int64(2), []byte("prev"), "2026-01-02 03:04:05.600000", nil, nil, nil, int64(1)},
		{[]byte("e2"), []byte("k2"), []byte("k2"), []byte{}, int64(0), nil, "2026-01-02 03:04:06.000000", nil, nil, nil, int64(2)},
	}, 2))

	events, err := store.FetchUnprocessedEvents(t.Context(), 10)
	require.NoError(t, err)
	require.Len(t, events, 2)
	require.Equal(t, "e1", events[0].Id)
	require.Equal(t, "k1", events[0].Key)
	require.Nil(t, events[0].Payload, "a NULL payload reads back as nil")
	require.NotNil(t, events[1].Payload, "an empty payload reads back as empty, not nil")
	require.Equal(t, created, events[0].CreatedAt, "DATETIME strings are parsed as UTC")
	require.Equal(t, "prev", *events[0].LastError)
	require.Nil(t, events[1].LastError)
	require.Equal(t, outbox.StatusInProgress, events[0].Status)
	require.NotEmpty(t, events[0].LockToken)
	require.Equal(t, events[0].LockToken, events[1].LockToken)

	calls := fake.Calls()
	require.Len(t, calls, 3, "one select per ready status, then the lock")
	for _, c := range calls[:2] {
		require.Contains(t, c.Query, "FOR UPDATE SKIP LOCKED")
		require.Contains(t, c.Query, "ORDER BY created_at, seq")
		require.True(t, c.InTx)
	}
	require.True(t, calls[2].InTx)
	require.Contains(t, calls[2].Query, "lock_token = ?")
	require.Equal(t, events[0].LockToken, calls[2].Args[1])
	require.Equal(t, 1, fake.Commits())
}

func TestFetchEmptyBatchLocksNothing(t *testing.T) {
	t.Parallel()
	store, _, fake := newStore(t, sqldb.DialectPostgres, func(q string, _ []any) testhelpers.FakeSQLReply {
		return testhelpers.FakeSQLReply{Columns: []string{"id"}}
	})
	events, err := store.FetchUnprocessedEvents(t.Context(), 10)
	require.NoError(t, err)
	require.Empty(t, events)
	require.NotNil(t, events)
	require.Len(t, fake.Calls(), 2, "the two selects and no lock")
}

func TestUpdateEventsFencesOnLockToken(t *testing.T) {
	t.Parallel()
	store, _, fake := newStore(t, sqldb.DialectPostgres, ok)
	msg := "handler failed"
	sent := outbox.Event{Id: "a", Status: outbox.StatusSent, Attempts: 1, LockToken: "t1", PublishedAt: time.Now()}
	failed := outbox.Event{Id: "b", Status: outbox.StatusFailed, Attempts: 3, LockToken: "t1", LastError: &msg, RetryAfter: 1500 * time.Millisecond}
	require.NoError(t, store.UpdateEvents(t.Context(), sent, failed))

	calls := fake.Calls()
	require.Len(t, calls, 3)
	require.Contains(t, calls[0].Query, "ORDER BY id FOR UPDATE", "both rows are locked in key order before the writes")
	require.Equal(t, []any{"a", "b"}, calls[0].Args)
	for _, c := range calls[1:] {
		require.True(t, c.InTx)
		require.Contains(t, c.Query, "lock_token = $")
	}
	require.Equal(t, []any{"sent", int64(1), "t1", "a"}, calls[1].Args)
	// status, attempts, error, locked_on, published?, retry?, retry secs, id, token
	require.Equal(t, []any{"failed", int64(3), []byte(msg), nil, false, true, 1.5, "b", "t1"}, calls[2].Args)
}

func TestUpdateEventsKeepsFirstOutcomePerClaim(t *testing.T) {
	t.Parallel()
	released := outbox.Event{Id: "a", Status: outbox.StatusPending, LockToken: "lease"}
	sent := outbox.Event{Id: "a", Status: outbox.StatusSent, LockToken: "lease", PublishedAt: time.Now()}
	failed := outbox.Event{Id: "a", Status: outbox.StatusFailed, LockToken: "lease", RetryAfter: time.Second}
	for _, tc := range []struct {
		name          string
		first, second outbox.Event
	}{
		{"pending then sent", released, sent},
		{"sent then pending", sent, released},
		{"single then grouped", failed, sent},
		{"grouped then single", sent, failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, _, fake := newStore(t, sqldb.DialectPostgres, ok)
			require.NoError(t, store.UpdateEvents(t.Context(), tc.first, tc.second))
			calls := fake.Calls()
			require.Len(t, calls, 1)
			require.Equal(t, string(tc.first.Status), calls[0].Args[0])
		})
	}
}

func TestUpdateEventsKeepsDistinctTokensForSameID(t *testing.T) {
	t.Parallel()
	store, _, fake := newStore(t, sqldb.DialectPostgres, ok)
	require.NoError(t, store.UpdateEvents(t.Context(),
		outbox.Event{Id: "a", Status: outbox.StatusPending, LockToken: "old"},
		outbox.Event{Id: "a", Status: outbox.StatusPending, LockToken: "current"}))

	calls := fake.Calls()
	require.Len(t, calls, 3)
	require.ElementsMatch(t, []any{"old", "current"}, []any{calls[1].Args[1], calls[2].Args[1]})
}

// The outcomes of a delivered batch differ only in their IDs, so the store
// records them with one statement instead of one round trip per event.
func TestUpdateEventsRecordsADeliveredBatchInOneStatement(t *testing.T) {
	t.Parallel()
	for dialect, order := range map[sqldb.Dialect]string{
		sqldb.DialectPostgres: "ORDER BY id FOR UPDATE",
		sqldb.DialectMySQL:    "FORCE INDEX (PRIMARY)",
	} {
		t.Run(string(dialect), func(t *testing.T) {
			t.Parallel()
			store, _, fake := newStore(t, dialect, ok)
			batch := make([]outbox.Event, 3)
			for i, id := range []string{"c", "a", "b"} {
				batch[i] = outbox.Event{Id: id, Status: outbox.StatusSent, Attempts: 1, LockToken: "lease", PublishedAt: time.Now()}
			}
			require.NoError(t, store.UpdateEvents(t.Context(), batch...))

			calls := fake.Calls()
			require.Len(t, calls, 1)
			require.True(t, calls[0].InTx)
			require.Contains(t, calls[0].Query, order)
			require.Len(t, calls[0].Args, 6)
			require.Equal(t, []any{"sent", int64(1), "lease"}, calls[0].Args[:3])
		})
	}
}

// A statement fences one lease, so events of several leases take one each.
func TestUpdateEventsFencesEachLease(t *testing.T) {
	t.Parallel()
	store, _, fake := newStore(t, sqldb.DialectPostgres, ok)
	require.NoError(t, store.UpdateEvents(t.Context(),
		outbox.Event{Id: "a", Status: outbox.StatusSent, Attempts: 1, LockToken: "t1", PublishedAt: time.Now()},
		outbox.Event{Id: "b", Status: outbox.StatusSent, Attempts: 1, LockToken: "t2", PublishedAt: time.Now()}))

	calls := fake.Calls()
	require.Len(t, calls, 3)
	require.Equal(t, []any{"a", "b"}, calls[0].Args)
	require.ElementsMatch(t, [][]any{{"t1", "a"}, {"t2", "b"}}, [][]any{calls[1].Args[2:], calls[2].Args[2:]})
}

func TestUpdateEventsReleasesClaimWithoutWritingAttemptHistory(t *testing.T) {
	t.Parallel()
	for _, dialect := range []sqldb.Dialect{sqldb.DialectPostgres, sqldb.DialectMySQL} {
		t.Run(string(dialect), func(t *testing.T) {
			t.Parallel()
			store, _, fake := newStore(t, dialect, ok)
			require.NoError(t, store.UpdateEvents(t.Context(), outbox.Event{
				Id: "claimed", Status: outbox.StatusPending, LockToken: "lease",
			}))

			calls := fake.Calls()
			require.Len(t, calls, 1)
			call := calls[0]
			require.True(t, call.InTx)
			require.NotContains(t, call.Query, "attempts =")
			require.NotContains(t, call.Query, "last_attempt_on")
			require.Contains(t, call.Query, "locked_on = NULL, lock_token = NULL, next_attempt_at = NULL")
			require.Contains(t, call.Query, "lock_token = ")
			require.Equal(t, "pending", call.Args[0])
			require.Equal(t, "lease", call.Args[1])
			require.EqualValues(t, "claimed", call.Args[2])
		})
	}
}

func TestStatsAndExpireMapping(t *testing.T) {
	t.Parallel()
	store, _, _ := newStore(t, sqldb.DialectPostgres, func(q string, _ []any) testhelpers.FakeSQLReply {
		if strings.HasPrefix(q, "SELECT") {
			return testhelpers.FakeSQLReply{Columns: []string{"p", "i", "d", "a"}, Rows: [][]driver.Value{{int64(3), int64(1), int64(2), int64(1500)}}}
		}
		return testhelpers.FakeSQLReply{Affected: 4}
	})
	st, err := store.Stats(t.Context())
	require.NoError(t, err)
	require.Equal(t, outbox.Stats{Pending: 3, InProgress: 1, DeadLettered: 2, OldestPendingAge: 1500 * time.Millisecond}, st)

	n, err := store.ExpireEvents(t.Context())
	require.NoError(t, err)
	require.Equal(t, int64(4), n)
}

func TestWatchIsUnsupported(t *testing.T) {
	t.Parallel()
	store, _, _ := newStore(t, sqldb.DialectPostgres, ok)
	ob := outbox.New(store, func(context.Context, outbox.Event) error { return nil })
	require.ErrorIs(t, ob.Watch(t.Context()), outbox.ErrWatchUnsupported)
}

func TestFetchLocksLargeBatchesInChunks(t *testing.T) {
	t.Parallel()
	rows := make([][]driver.Value, 2500)
	for i := range rows {
		rows[i] = []driver.Value{"e" + strconv.Itoa(i), []byte("k"), []byte("k"), nil, int64(0), nil, time.Now(), nil, nil, nil, int64(i)}
	}
	store, _, fake := newStore(t, sqldb.DialectPostgres, readyRows(rows, 1000))

	events, err := store.FetchUnprocessedEvents(t.Context(), 2500)
	require.NoError(t, err)
	require.Len(t, events, 2500)
	var locks []testhelpers.FakeSQLCall
	for _, c := range fake.Calls() {
		if strings.HasPrefix(c.Query, "UPDATE") {
			locks = append(locks, c)
		}
	}
	require.Len(t, locks, 3, "2500 IDs lock in three statements")
	total := 0
	for _, c := range locks {
		require.True(t, c.InTx)
		require.LessOrEqual(t, len(c.Args), 1002)
		require.Equal(t, events[0].LockToken, c.Args[1], "one token for the whole batch")
		total += len(c.Args) - 2
	}
	require.Equal(t, 2500, total)
}

const explainClaim = "EXPLAIN (VERBOSE, FORMAT JSON) "

func withUsableProbe(respond func(string, []any) testhelpers.FakeSQLReply) func(string, []any) testhelpers.FakeSQLReply {
	return func(query string, args []any) testhelpers.FakeSQLReply {
		if strings.HasPrefix(query, explainClaim) {
			return testhelpers.FakeSQLReply{
				Columns: []string{"QUERY PLAN"},
				Rows: [][]driver.Value{{`[{"Plan":{"Plans":[{"Node Type":"Limit","Parent Relationship":"SubPlan","Plans":[` +
					`{"Node Type":"Index Scan","Alias":"earlier","Index Cond":"((substr(COALESCE(earlier.order_key, earlier.topic), 1, 255) = ` +
					`substr(COALESCE(candidate.order_key, candidate.topic), 1, 255)) AND (earlier.seq < candidate.seq))"}]}]}}]`}},
			}
		}
		return respond(query, args)
	}
}

func TestClaimSQL(t *testing.T) {
	t.Parallel()

	const pgTimes = "created_at, published_at, last_attempt_on, expires_at"
	const myTimes = "DATE_FORMAT(created_at, '%Y-%m-%d %H:%i:%s.%f'), DATE_FORMAT(published_at, '%Y-%m-%d %H:%i:%s.%f'), " +
		"DATE_FORMAT(last_attempt_on, '%Y-%m-%d %H:%i:%s.%f'), DATE_FORMAT(expires_at, '%Y-%m-%d %H:%i:%s.%f')"
	const pgPrefix = "substr(COALESCE(%[1]s.order_key, %[1]s.topic), 1, 255) = substr(COALESCE(candidate.order_key, candidate.topic), 1, 255)" +
		" AND %[1]s.status IN ('pending', 'in-progress', 'failed') AND %[1]s.seq %[2]s candidate.seq"
	const pgSameKey = "COALESCE(%[1]s.order_key, %[1]s.topic) = COALESCE(candidate.order_key, candidate.topic)"
	pgLaterInProgress := "NOT EXISTS (SELECT 1 FROM \"app\".\"events\" AS later WHERE " + fmt.Sprintf(pgPrefix, "later", ">") +
		" AND " + fmt.Sprintf(pgSameKey, "later") + " AND later.status = 'in-progress')"
	pgGuard := " AND CASE (SELECT " + fmt.Sprintf(pgSameKey, "earlier") + " FROM \"app\".\"events\" AS earlier WHERE " + fmt.Sprintf(pgPrefix, "earlier", "<") +
		" ORDER BY substr(COALESCE(earlier.order_key, earlier.topic), 1, 255) DESC, earlier.seq DESC LIMIT 1)" +
		" WHEN true THEN false WHEN false THEN NOT EXISTS (SELECT 1 FROM \"app\".\"events\" AS earlier WHERE " + fmt.Sprintf(pgPrefix, "earlier", "<") +
		" AND " + fmt.Sprintf(pgSameKey, "earlier") + ") AND " + pgLaterInProgress + " ELSE " + pgLaterInProgress + " END"
	myGuard := " AND NOT EXISTS (SELECT 1 FROM `app`.`events` AS earlier WHERE " +
		"(earlier.order_key = COALESCE(candidate.order_key, candidate.topic) OR (earlier.order_key IS NULL AND earlier.topic = COALESCE(candidate.order_key, candidate.topic)))" +
		" AND earlier.status IN ('pending', 'in-progress', 'failed') AND (earlier.seq < candidate.seq OR earlier.status = 'in-progress'))"
	for _, tc := range []struct {
		dialect                          sqldb.Dialect
		table, times, now, status, limit string
		guard                            string
		setup                            []string // statements before the reads of an ordered claim
	}{
		{sqldb.DialectPostgres, `"app"."events"`, pgTimes, "now()", "$1", "$2", pgGuard, []string{"SET LOCAL jit = off"}},
		{sqldb.DialectMySQL, "`app`.`events`", myTimes, "UTC_TIMESTAMP(6)", "?", "?", myGuard, nil},
	} {
		for _, ordered := range []bool{false, true} {
			t.Run(string(tc.dialect)+"/ordered="+strconv.FormatBool(ordered), func(t *testing.T) {
				opts := []sqldb.Option{sqldb.WithTableName("app.events")}
				from, guard := tc.table, ""
				var setup []string
				if ordered {
					opts = append(opts, sqldb.WithKeyOrder())
					from += " AS candidate"
					guard, setup = tc.guard, tc.setup
				}
				db, fake := testhelpers.NewFakeSQL(t, withUsableProbe(readyRows(nil, 0)))
				store, err := sqldb.New(db, tc.dialect, opts...)
				require.NoError(t, err)
				_, err = store.FetchUnprocessedEvents(t.Context(), 17)
				require.NoError(t, err)
				calls := fake.Calls()
				if ordered && tc.dialect == sqldb.DialectPostgres {
					settings := []string{"enable_seqscan", "enable_bitmapscan", "enable_tidscan", "enable_sort"}
					require.Greater(t, len(calls), len(settings)+1)
					for i, setting := range settings {
						require.Equal(t, "SET LOCAL "+setting+" = off", calls[i].Query)
						require.True(t, calls[i].InTx)
					}
					probe := calls[len(settings)]
					require.True(t, probe.InTx)
					require.Equal(t, explainClaim+calls[len(settings)+2].Query, probe.Query)
					require.Equal(t, []any{"pending", int64(1)}, probe.Args)
					require.Equal(t, 1, fake.Rollbacks(), "planner transaction is rolled back")
					calls = calls[len(settings)+1:]
				}
				require.Len(t, calls, len(setup)+2)
				for i, stmt := range setup {
					require.Equal(t, stmt, calls[i].Query)
					require.True(t, calls[i].InTx)
				}
				for i, status := range []outbox.Status{outbox.StatusPending, outbox.StatusFailed} {
					cols := "id, topic, COALESCE(order_key, topic), payload, attempts, error, " + tc.times + ", seq"
					backoff := ""
					if status == outbox.StatusFailed {
						backoff = " AND (next_attempt_at IS NULL OR next_attempt_at <= " + tc.now + ")"
					}
					unexpired := " AND (expires_at IS NULL OR expires_at > " + tc.now + ")"
					scan := " FROM " + from + " WHERE status = " + tc.status + backoff + unexpired + guard + " ORDER BY created_at, seq LIMIT " + tc.limit
					query := "SELECT " + cols + scan + " FOR UPDATE SKIP LOCKED"
					if ordered && tc.dialect == sqldb.DialectMySQL {
						query = "SELECT " + cols + " FROM (SELECT id AS head_id, status AS head_status" + scan +
							") AS heads STRAIGHT_JOIN " + tc.table + " FORCE INDEX (PRIMARY) ON id = heads.head_id" +
							" WHERE status = heads.head_status" + backoff + unexpired + " FOR UPDATE SKIP LOCKED"
					}
					call := calls[len(setup)+i]
					require.Equal(t, query, call.Query)
					require.Equal(t, []any{string(status), int64(17)}, call.Args)
				}
			})
		}
	}
}

func TestOrderedClaimRollsBackWhenDisablingJITFails(t *testing.T) {
	t.Parallel()
	db, fake := testhelpers.NewFakeSQL(t, withUsableProbe(func(query string, args []any) testhelpers.FakeSQLReply {
		if query == "SET LOCAL jit = off" {
			return testhelpers.FakeSQLReply{Err: errBoom}
		}
		return ok(query, args)
	}))
	store, err := sqldb.New(db, sqldb.DialectPostgres, sqldb.WithKeyOrder())
	require.NoError(t, err)

	claimed, err := store.FetchUnprocessedEvents(t.Context(), 1)
	require.ErrorIs(t, err, errBoom)
	require.ErrorContains(t, err, "disable JIT for the outbox claim")
	require.Empty(t, claimed)
	calls := fake.Calls()
	require.Equal(t, "SET LOCAL jit = off", calls[len(calls)-1].Query)
	require.Equal(t, 2, fake.Rollbacks())
	require.Zero(t, fake.Commits())
}

func TestOrderedClaimAcrossStatusReads(t *testing.T) {
	t.Parallel()
	created := time.Now()
	db, _ := testhelpers.NewFakeSQL(t, withUsableProbe(func(query string, args []any) testhelpers.FakeSQLReply {
		if !strings.HasPrefix(query, "SELECT") {
			return testhelpers.FakeSQLReply{Affected: 1}
		}
		if strings.HasPrefix(query, "SELECT candidate.id") {
			require.ElementsMatch(t, []any{"high", "low"}, args)
			require.Contains(t, query, "COALESCE((SELECT peer.status")
			require.Contains(t, query, "peer.id = later.id FOR UPDATE SKIP LOCKED), 'in-progress') = 'in-progress'")
			return testhelpers.FakeSQLReply{Columns: []string{"id"}, Rows: [][]driver.Value{{"low"}}}
		}
		// The lower sequence becomes visible only to the second SELECT.
		id, seq, stamp := "high", int64(11), created
		if args[0] == string(outbox.StatusFailed) {
			id, seq, stamp = "low", 10, created.Add(time.Minute)
		}
		return testhelpers.FakeSQLReply{
			Columns: []string{"id", "topic", "order_key", "payload", "attempts", "error", "c", "p", "l", "e", "seq"},
			Rows:    [][]driver.Value{{[]byte(id), []byte("orders"), []byte("key"), nil, int64(0), nil, stamp, nil, nil, nil, seq}},
		}
	}))
	store, err := sqldb.New(db, sqldb.DialectPostgres, sqldb.WithKeyOrder())
	require.NoError(t, err)
	claimed, err := store.FetchUnprocessedEvents(t.Context(), 2)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	require.Equal(t, "low", claimed[0].Id)
}

func TestEnsureSchemaKeyOrder(t *testing.T) {
	t.Parallel()
	for _, dialect := range []sqldb.Dialect{sqldb.DialectPostgres, sqldb.DialectMySQL} {
		t.Run(string(dialect), func(t *testing.T) {
			db, fake := testhelpers.NewFakeSQL(t, withUsableProbe(ok))
			store, err := sqldb.New(db, dialect, sqldb.WithKeyOrder())
			require.NoError(t, err)
			require.NoError(t, store.EnsureSchema(t.Context()))
			calls := fake.Calls()
			if dialect == sqldb.DialectPostgres {
				require.Equal(t, `CREATE INDEX IF NOT EXISTS "events_outbox_order_key_idx" ON "events_outbox" (substr(COALESCE(order_key, topic), 1, 255), seq) WHERE status IN ('pending', 'in-progress', 'failed')`, calls[len(calls)-6].Query)
				require.True(t, strings.HasPrefix(calls[len(calls)-1].Query, explainClaim))
			} else {
				require.Len(t, calls, 1)
				require.Contains(t, calls[0].Query, "INDEX `events_outbox_order_key_idx` (order_key(255), status, seq)")
			}
		})
	}
}

func TestAsynchronousCommitIsScopedToDispatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, d := range []sqldb.Dialect{sqldb.DialectPostgres, sqldb.DialectMySQL} {
		t.Run(string(d), func(t *testing.T) {
			db, fake := testhelpers.NewFakeSQL(t, readyRows(nil, 1))
			var business *sql.Tx
			store, err := sqldb.New(db, d, sqldb.WithAsynchronousCommit(), sqldb.WithTxResolver(func(context.Context) (*sql.Tx, bool, error) {
				return business, business != nil, nil
			}))
			require.NoError(t, err)
			tx, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			require.NoError(t, store.SaveEvents(sqldb.WithTx(ctx, tx), pending("business")))
			require.NoError(t, tx.Commit())
			require.NoError(t, store.SaveEvents(ctx, pending("standalone")))
			require.NoError(t, store.SaveEvents(ctx, make([]outbox.Event, 501)...))
			for _, c := range fake.Calls() {
				require.True(t, strings.HasPrefix(c.Query, "INSERT INTO"), c.Query)
			}

			business, err = db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = business.Rollback() }()
			commits := fake.Commits()
			_, err = store.FetchUnprocessedEvents(ctx, 1)
			require.NoError(t, err)
			require.NoError(t, store.UpdateEvents(ctx, pending("claimed")))
			require.NoError(t, store.UnlockStuckEvents(ctx, time.Minute))
			_, err = store.ExpireEvents(ctx)
			require.NoError(t, err)
			require.NoError(t, store.DeleteProcessedEvents(ctx, time.Hour))
			require.NoError(t, business.Rollback())
			settings := 0
			for _, c := range fake.Calls() {
				if c.Query == "SET LOCAL synchronous_commit = off" {
					require.True(t, c.InTx)
					settings++
				}
			}
			if d == sqldb.DialectPostgres {
				require.Equal(t, commits+5, fake.Commits())
				require.Equal(t, 5, settings)
			} else {
				require.Equal(t, commits+3, fake.Commits(), "claim, update and paged unlock use transactions")
				require.Zero(t, settings)
			}
		})
	}
}

func TestFetchZeroBatch(t *testing.T) {
	t.Parallel()
	store, _, fake := newStore(t, sqldb.DialectPostgres, readyRows(nil, 0))
	events, err := store.FetchUnprocessedEvents(t.Context(), 0)
	require.ErrorIs(t, err, coreerrs.ErrInvalidArgument)
	require.Empty(t, events)
	require.Empty(t, fake.Calls())
}
