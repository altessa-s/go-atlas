// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package outboxit_test

import (
	"bytes"
	"log/slog"
	"maps"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/sqldialect"
	"github.com/altessa-s/go-atlas/reliability/outbox"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
	outboxsql "github.com/altessa-s/go-atlas/reliability/outbox/storages/sqldb"
)

func TestPostgresOrderKeyIndexValidation(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"missing", "descending sequence", "reversed keys", "wrong expression columns", "invalid"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			b := newSQLFixture(t, sqlSpecs()[0]).sql
			ctx := t.Context()
			store, err := outboxsql.New(b.db, b.dialect, outboxsql.WithTableName(b.events), outboxsql.WithKeyOrder())
			require.NoError(t, err)
			index := b.events + "_order_key_idx"
			definition := " ON " + b.events + " (" + orderPrefix + ", seq)" + orderPredicate

			switch state {
			case "descending sequence":
				b.exec(t, "CREATE INDEX "+index+" ON "+b.events+" ("+orderPrefix+", seq DESC)"+orderPredicate)
			case "reversed keys":
				b.exec(t, "CREATE INDEX "+index+" ON "+b.events+" (seq, "+orderPrefix+")"+orderPredicate)
			case "wrong expression columns":
				b.exec(t, "CREATE INDEX "+index+" ON "+b.events+" (substr(COALESCE(topic, order_key), 1, 255), seq)"+orderPredicate)
			case "invalid":
				// Duplicate index entries make the concurrent build fail
				// after registering the index. IF NOT EXISTS skips it.
				b.exec(t, "INSERT INTO "+b.events+" (id, seq, topic, status, created_at) OVERRIDING SYSTEM VALUE"+
					" VALUES ('one', 1, 'topic', 'pending', now()), ('two', 1, 'topic', 'pending', now())")
				_, err := b.db.ExecContext(ctx, "CREATE UNIQUE INDEX CONCURRENTLY "+index+definition)
				require.Equal(t, "23505", sqldialect.SQLState(err))
				var valid bool
				require.NoError(t, b.db.QueryRowContext(ctx, "SELECT indisvalid FROM pg_index WHERE indexrelid = $1::regclass", index).Scan(&valid))
				require.False(t, valid)
			}

			_, err = store.FetchUnprocessedEvents(ctx, 1)
			require.ErrorIs(t, err, coreerrs.ErrFailedPrecondition)
			require.ErrorContains(t, err, "Rebuild the invalid index")
			require.ErrorContains(t, err, "CREATE INDEX ON")
			require.ErrorContains(t, err, orderPredicate)
			if state != "missing" {
				require.ErrorIs(t, store.EnsureSchema(ctx), coreerrs.ErrFailedPrecondition)
			}

			// A valid definition under another name suffices, and the
			// same store retries validation after the migration is repaired.
			b.exec(t, "CREATE INDEX "+b.events+"_renamed"+definition)
			_, err = store.FetchUnprocessedEvents(ctx, 1)
			require.NoError(t, err)
			require.NoError(t, store.EnsureSchema(ctx))
		})
	}
}

const (
	orderPrefix    = "substr(COALESCE(order_key, topic), 1, 255)"
	orderPredicate = " WHERE status IN ('pending', 'in-progress', 'failed')"
)

func TestPostgresOrderIndexSessionSettings(t *testing.T) {
	t.Parallel()
	for name, settings := range map[string]map[string]string{
		"quoted identifiers": {"quote_all_identifiers": "on"},
		"search path":        {"search_path": "pg_catalog", "standard_conforming_strings": "off", "DateStyle": "ISO, DMY"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spec := sqlSpecs()[0]
			b := newSQLFixtureWithoutSchema(t, spec)
			cfg, err := pgx.ParseConfig(spec.DSN())
			require.NoError(t, err)
			maps.Copy(cfg.RuntimeParams, settings)
			db := stdlib.OpenDB(*cfg)
			t.Cleanup(func() { _ = db.Close() })
			opts := []outboxsql.Option{outboxsql.WithTableName("public." + b.events), outboxsql.WithKeyOrder()}
			creator, err := outboxsql.New(db, b.dialect, opts...)
			require.NoError(t, err)
			require.NoError(t, creator.EnsureSchema(t.Context()))

			// Use a fresh store to exercise claim-time validation under
			// the same session settings, independently of the DDL check.
			dispatcher, err := outboxsql.New(db, b.dialect, opts...)
			require.NoError(t, err)
			_, err = dispatcher.FetchUnprocessedEvents(t.Context(), 1)
			require.NoError(t, err)
		})
	}
}

func TestPostgresOrderIndexCompatibleShapes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, suffix string
		warns        bool
	}{
		{name: "renamed", suffix: ")" + orderPredicate},
		{name: "include", suffix: ") INCLUDE (id)" + orderPredicate},
		{name: "trailing key", suffix: ", id)" + orderPredicate},
		{name: "uncertain predicate", suffix: ") WHERE status = 'pending' OR status = 'in-progress' OR status = 'failed'", warns: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newSQLFixture(t, sqlSpecs()[0]).sql
			b.exec(t, "CREATE INDEX "+b.events+"_renamed ON "+b.events+" ("+orderPrefix+", seq"+tc.suffix)
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			ctx := t.Context()
			for range 2 {
				store, err := outboxsql.New(b.db, b.dialect, outboxsql.WithTableName(b.events), outboxsql.WithKeyOrder(), outboxsql.WithLogger(logger))
				require.NoError(t, err)
				for range 2 {
					require.NoError(t, store.SaveEvents(ctx, event("test", "payload")))
					claimed, err := store.FetchUnprocessedEvents(ctx, 1)
					require.NoError(t, err)
					require.Len(t, claimed, 1)
					claimed[0].Status = outbox.StatusSent
					require.NoError(t, store.UpdateEvents(ctx, claimed...))
				}
			}
			want := 0
			if tc.warns {
				want = 2
			}
			require.Equal(t, want, strings.Count(logs.String(), "slow ordered claims"), logs.String())
		})
	}
}
