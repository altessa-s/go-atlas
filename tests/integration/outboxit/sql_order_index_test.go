// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package outboxit_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/sqldialect"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
	outboxsql "github.com/altessa-s/go-atlas/reliability/outbox/storages/sqldb"
)

func TestPostgresOrderKeyIndexValidation(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"missing", "wrong definition", "invalid"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			b := newSQLFixture(t, sqlSpecs()[0]).sql
			ctx := t.Context()
			store, err := outboxsql.New(b.db, b.dialect, outboxsql.WithTableName(b.events), outboxsql.WithKeyOrder())
			require.NoError(t, err)
			index := b.events + "_order_key_idx"
			definition := " ON " + b.events + " (substr(COALESCE(order_key, topic), 1, 255), seq)" +
				" WHERE status IN ('pending', 'in-progress', 'failed')"

			switch state {
			case "wrong definition":
				b.exec(t, "CREATE INDEX "+index+" ON "+b.events+" (seq)")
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
