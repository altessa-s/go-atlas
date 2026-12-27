// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package outboxit_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/sqldialect"
	"github.com/altessa-s/go-atlas/reliability/outbox"
	"github.com/altessa-s/go-atlas/tests/integration/internal/livebackend"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
	outboxsql "github.com/altessa-s/go-atlas/reliability/outbox/storages/sqldb"
)

const (
	orderPrefix    = "substr(COALESCE(order_key, topic), 1, 255)"
	orderPredicate = " WHERE status IN ('pending', 'in-progress', 'failed')"
)

func TestPostgresProbePlanRejectsSequenceLeadingIndexes(t *testing.T) {
	t.Parallel()
	for name, index := range map[string][2]string{
		"unique sequence":  {"UNIQUE ", "(seq)"},
		"plain sequence":   {"", "(seq)"},
		"partial sequence": {"", "(seq)" + orderPredicate},
		"reversed keys":    {"", "(seq, " + orderPrefix + ")" + orderPredicate},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newSQLFixture(t, sqlSpecs()[0]).sql
			b.exec(t, "CREATE "+index[0]+"INDEX ON "+b.events+" "+index[1])
			store := newOrderedPostgresStore(t, b.db, b.events)
			_, err := store.FetchUnprocessedEvents(t.Context(), 1)
			requireProbeConfigurationError(t, b.events, err)
		})
	}
}

func TestPostgresProbePlanPolicySubquery(t *testing.T) {
	t.Parallel()
	b, db, trace := postgresProbePolicyFixture(t)
	b.exec(t, "INSERT INTO "+b.orders+" VALUES ('probe-first', 1), ('probe-second', 1)")
	b.exec(t, "CREATE POLICY probe ON "+b.events+" USING ((SELECT total > 0 FROM "+b.orders+
		" WHERE id = "+b.events+".id LIMIT 1))")
	cleanupProbePolicy(t, b, "DROP POLICY probe ON "+b.events)
	b.exec(t, "CREATE INDEX ON "+b.events+" ("+orderPrefix+", seq)"+orderPredicate)
	var logs bytes.Buffer
	store := newOrderedPostgresStore(t, db, b.events, outboxsql.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	roundTripOrderedClaim(t, store)
	require.Equal(t, 1, strings.Count(logs.String(), "outbox predecessor index verification inconclusive"))
	require.Equal(t, 1, trace.explains)
}

func TestPostgresProbePlanPartitions(t *testing.T) {
	t.Parallel()
	for name, missingIndex := range map[string]string{
		"both indexed": "", "first unindexed": "first", "second unindexed": "second",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spec := sqlSpecs()[0]
			b := newSQLFixture(t, spec).sql
			parent := livebackend.SQLTable(t, b.db, "obit_parts")
			b.exec(t, "CREATE TABLE "+parent+" (LIKE "+b.events+" INCLUDING ALL EXCLUDING INDEXES, PRIMARY KEY (id)) PARTITION BY LIST (id)")
			for _, part := range []string{"first", "second"} {
				child := parent + "_" + part
				b.exec(t, "CREATE TABLE "+child+" PARTITION OF "+parent+" FOR VALUES IN ('probe-"+part+"')")
				if part != missingIndex {
					b.exec(t, "CREATE INDEX ON "+child+" ("+orderPrefix+", seq)"+orderPredicate)
				}
			}

			cfg, err := pgx.ParseConfig(spec.DSN())
			require.NoError(t, err)
			trace := &probeExplainTrace{}
			cfg.Tracer = trace
			db := stdlib.OpenDB(*cfg)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			var logs bytes.Buffer
			store := newOrderedPostgresStore(t, db, parent, outboxsql.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			if missingIndex == "" {
				roundTripOrderedClaim(t, store)
			} else {
				_, err := store.FetchUnprocessedEvents(t.Context(), 1)
				requireProbeConfigurationError(t, parent, err)
			}
			require.Empty(t, logs.String())
			require.Equal(t, 1, trace.explains)
		})
	}
}

func TestPostgresProbePlanClaimRetry(t *testing.T) {
	t.Parallel()
	b, db, trace := postgresProbePolicyFixture(t)
	check := b.events + "_policy_check"
	b.exec(t, "CREATE FUNCTION "+check+"() RETURNS boolean LANGUAGE plpgsql IMMUTABLE AS $$ BEGIN "+
		"IF current_setting('transaction_read_only') = 'on' THEN RAISE EXCEPTION 'probe test rejects read-only planning'; END IF; "+
		"RETURN true; END $$")
	cleanupProbePolicy(t, b, "DROP FUNCTION "+check+"() CASCADE")
	b.exec(t, "CREATE POLICY probe ON "+b.events+" USING ("+check+"())")
	var logs bytes.Buffer
	store := newOrderedPostgresStore(t, db, b.events, outboxsql.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	roundTripOrderedClaim(t, store)
	require.Contains(t, logs.String(), "probe test rejects read-only planning")
	require.Equal(t, 1, trace.explains)
}

func cleanupProbePolicy(t testing.TB, b *sqlBackend, query string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		_, err := b.db.ExecContext(ctx, query)
		require.NoError(t, err)
	})
}

func postgresProbePolicyFixture(t testing.TB) (*sqlBackend, *sql.DB, *probeExplainTrace) {
	t.Helper()
	spec := sqlSpecs()[0]
	b := newSQLFixture(t, spec).sql
	var canCreateRole bool
	require.NoError(t, b.db.QueryRowContext(t.Context(), `SELECT rolcreaterole OR rolsuper FROM pg_catalog.pg_roles
		WHERE rolname = current_user`).Scan(&canCreateRole))
	if !canCreateRole {
		t.Skip("outbox policy probe tests require CREATEROLE or superuser")
	}
	role := b.events + "_role"
	b.exec(t, "CREATE ROLE "+role)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		_, err := b.db.ExecContext(ctx, "DROP OWNED BY "+role)
		require.NoError(t, err)
		_, err = b.db.ExecContext(ctx, "DROP ROLE "+role)
		require.NoError(t, err)
	})
	b.exec(t, "GRANT "+role+" TO CURRENT_USER")
	b.exec(t, "GRANT SELECT, INSERT, UPDATE ON "+b.events+" TO "+role)
	b.exec(t, "GRANT SELECT ON "+b.orders+" TO "+role)
	b.exec(t, "ALTER TABLE "+b.events+" ENABLE ROW LEVEL SECURITY")
	cfg, err := pgx.ParseConfig(directDSN(spec))
	require.NoError(t, err)
	cfg.RuntimeParams["role"] = role
	trace := &probeExplainTrace{}
	cfg.Tracer = trace
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	var active bool
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT row_security_active($1::regclass)", b.events).Scan(&active))
	require.True(t, active)
	return b, db, trace
}

type probeExplainTrace struct {
	explains int
}

func (p *probeExplainTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "EXPLAIN ") {
		p.explains++
	}
	return ctx
}

func (*probeExplainTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPostgresProbePlanRejectsMissingAccessPath(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"missing", "invalid", "partial predicate omits failed"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			b := newSQLFixture(t, sqlSpecs()[0]).sql
			ctx := t.Context()
			store := newOrderedPostgresStore(t, b.db, b.events)
			index := b.events + "_order_key_idx"
			definition := " ON " + b.events + " (" + orderPrefix + ", seq)" + orderPredicate

			switch state {
			case "invalid":
				// Duplicate entries abort the concurrent build after PostgreSQL
				// registers it. EnsureSchema skips the resulting invalid index.
				b.exec(t, "INSERT INTO "+b.events+" (id, seq, topic, status, created_at) OVERRIDING SYSTEM VALUE"+
					" VALUES ('one', 1, 'topic', 'pending', now()), ('two', 1, 'topic', 'pending', now())")
				_, err := b.db.ExecContext(ctx, "CREATE UNIQUE INDEX CONCURRENTLY "+index+definition)
				require.Equal(t, "23505", sqldialect.SQLState(err))
				var valid bool
				require.NoError(t, b.db.QueryRowContext(ctx, "SELECT indisvalid FROM pg_index WHERE indexrelid = $1::regclass", index).Scan(&valid))
				require.False(t, valid)
				b.exec(t, "DELETE FROM "+b.events)
			case "partial predicate omits failed":
				b.exec(t, "CREATE INDEX "+index+" ON "+b.events+" ("+orderPrefix+", seq) WHERE status IN ('pending', 'in-progress')")
			}

			_, err := store.FetchUnprocessedEvents(ctx, 1)
			requireProbeConfigurationError(t, b.events, err)
			if state == "missing" {
				require.NoError(t, store.EnsureSchema(ctx)) // Creates the missing index.
			} else {
				requireProbeConfigurationError(t, b.events, store.EnsureSchema(ctx))
				b.exec(t, "CREATE INDEX "+b.events+"_repaired"+definition)
			}
			// The same store can claim after repair, since failures aren't cached.
			roundTripOrderedClaim(t, store)
		})
	}
}

func requireProbeConfigurationError(t *testing.T, table string, err error) {
	t.Helper()
	require.ErrorIs(t, err, coreerrs.ErrFailedPrecondition)
	require.ErrorContains(t, err, "invalid index left by a failed CREATE INDEX CONCURRENTLY")
	require.ErrorContains(t, err, `CREATE INDEX ON "`+table+`" (`+orderPrefix+", seq)"+orderPredicate)
}

func TestPostgresProbePlanSessionSettings(t *testing.T) {
	t.Parallel()
	for name, setting := range map[string]string{
		"quoted identifiers": "SET quote_all_identifiers = on",
		"search path":        "SET search_path = pg_catalog",
		"tid scan disabled":  "SET enable_tidscan = off",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spec := sqlSpecs()[0]
			b := newSQLFixtureWithoutSchema(t, spec)
			cfg, err := pgx.ParseConfig(directDSN(spec))
			require.NoError(t, err)
			db := stdlib.OpenDB(*cfg, stdlib.OptionAfterConnect(func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, setting)
				return err
			}))
			db.SetMaxOpenConns(1)
			t.Cleanup(func() { require.NoError(t, db.Close()) })

			type sessionSettings struct {
				pid                                int
				seqscan, bitmapscan, tidscan, sort string
			}
			readSettings := func() sessionSettings {
				t.Helper()
				var s sessionSettings
				require.NoError(t, db.QueryRowContext(t.Context(), `SELECT pg_backend_pid(),
					current_setting('enable_seqscan'), current_setting('enable_bitmapscan'),
					current_setting('enable_tidscan'), current_setting('enable_sort')`).
					Scan(&s.pid, &s.seqscan, &s.bitmapscan, &s.tidscan, &s.sort))
				return s
			}
			before := readSettings()
			var logs bytes.Buffer
			opts := outboxsql.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))
			table := "public." + b.events
			creator := newOrderedPostgresStore(t, db, table, opts)
			require.NoError(t, creator.EnsureSchema(t.Context()))
			require.Equal(t, before, readSettings())
			// A fresh store exercises claim-time validation independently of DDL.
			dispatcher := newOrderedPostgresStore(t, db, table, opts)
			roundTripOrderedClaim(t, dispatcher)
			require.Empty(t, logs.String())
			require.Equal(t, before, readSettings())
		})
	}
}

func TestPostgresProbePlanCompatibleIndexes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, keys, direction string
	}{
		{name: "renamed", keys: ", seq)"},
		{name: "include", keys: ", seq) INCLUDE (id)"},
		{name: "trailing key", keys: ", seq, id)"},
		{name: "descending prefix", keys: " DESC, seq)", direction: "Backward"},
		{name: "descending sequence", keys: ", seq DESC)", direction: "Forward"},
		{name: "bigint domain", keys: ", seq)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := sqlSpecs()[0]
			b := newSQLFixture(t, spec).sql
			if tc.name == "bigint domain" {
				// PostgreSQL identity columns require a built-in integer type.
				// A sequence-backed default gives the domain column the same
				// insertion behavior in a migration-managed table.
				domain, sequence := b.events+"_seq_domain", b.events+"_domain_seq"
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
					defer cancel()
					_, err := b.db.ExecContext(ctx, "DROP DOMAIN IF EXISTS "+domain+" CASCADE")
					require.NoError(t, err)
				})
				b.exec(t, "CREATE DOMAIN "+domain+" AS bigint")
				b.exec(t, "ALTER TABLE "+b.events+" ALTER COLUMN seq DROP IDENTITY")
				b.exec(t, "ALTER TABLE "+b.events+" ALTER COLUMN seq TYPE "+domain)
				b.exec(t, "CREATE SEQUENCE "+sequence+" OWNED BY "+b.events+".seq")
				b.exec(t, "ALTER TABLE "+b.events+" ALTER COLUMN seq SET DEFAULT nextval('"+sequence+"')")
			}
			index := b.events + "_renamed"
			b.exec(t, "CREATE INDEX "+index+" ON "+b.events+" ("+orderPrefix+tc.keys+orderPredicate)

			cfg, err := pgx.ParseConfig(spec.DSN())
			require.NoError(t, err)
			trace := &pendingClaimTrace{}
			cfg.Tracer = trace
			db := stdlib.OpenDB(*cfg)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			var logs bytes.Buffer
			store := newOrderedPostgresStore(t, db, b.events, outboxsql.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			roundTripOrderedClaim(t, store)
			require.Empty(t, logs.String())
			if tc.direction != "" {
				assertPredecessorDirection(t, b, trace, index, tc.direction)
			}
		})
	}
}

func newOrderedPostgresStore(t *testing.T, db *sql.DB, table string, opts ...outboxsql.Option) *outboxsql.Store {
	t.Helper()
	store, err := outboxsql.New(db, outboxsql.DialectPostgres, append(opts, outboxsql.WithTableName(table), outboxsql.WithKeyOrder())...)
	require.NoError(t, err)
	return store
}

func roundTripOrderedClaim(t *testing.T, store *outboxsql.Store) {
	t.Helper()
	ctx := t.Context()
	first := outbox.Event{Id: "probe-first", Key: "topic", OrderKey: "group", Payload: []byte("first"), Status: outbox.StatusPending}
	second := first
	second.Id, second.Payload = "probe-second", []byte("second")
	require.NoError(t, store.SaveEvents(ctx, first, second))
	for _, want := range []outbox.Event{first, second} {
		claimed, err := store.FetchUnprocessedEvents(ctx, 2)
		require.NoError(t, err)
		require.Len(t, claimed, 1)
		require.Equal(t, want.Id, claimed[0].Id)
		require.Equal(t, want.Payload, claimed[0].Payload)
		require.Equal(t, outbox.StatusInProgress, claimed[0].Status)
		require.NotEmpty(t, claimed[0].LockToken)
		claimed[0].Status = outbox.StatusSent
		require.NoError(t, store.UpdateEvents(ctx, claimed...))
	}
	stats, err := store.Stats(ctx)
	require.NoError(t, err)
	require.Zero(t, stats.Pending)
	require.Zero(t, stats.InProgress)
}

func assertPredecessorDirection(t *testing.T, b *sqlBackend, trace *pendingClaimTrace, index, direction string) {
	t.Helper()
	require.NotEmpty(t, trace.query)
	tx, err := b.db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	for _, setting := range []string{"enable_seqscan", "enable_bitmapscan", "enable_tidscan", "enable_sort"} {
		_, err := tx.ExecContext(t.Context(), "SET LOCAL "+setting+" = off")
		require.NoError(t, err)
	}
	var raw []byte
	require.NoError(t, tx.QueryRowContext(t.Context(), "EXPLAIN (FORMAT JSON) "+trace.query, trace.args...).Scan(&raw))
	var result []struct{ Plan claimPlan }
	require.NoError(t, json.Unmarshal(raw, &result))
	require.Len(t, result, 1)
	probe := result[0].Plan.findSubplan("SubPlan 1")
	require.NotNil(t, probe)
	require.Len(t, probe.Plans, 1)
	scan := probe.Plans[0]
	require.Equal(t, "Index Scan", scan.NodeType)
	require.Equal(t, index, scan.IndexName)
	require.Equal(t, direction, scan.ScanDirection)
	t.Logf("predecessor used %s %s on %s", scan.ScanDirection, scan.NodeType, scan.IndexName)
}
