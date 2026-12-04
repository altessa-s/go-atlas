// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package sqldb_test

import (
	"bytes"
	"database/sql/driver"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers"
	"github.com/altessa-s/go-atlas/reliability/outbox/storages/sqldb"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

type catalogConnectionLoss struct{}

func (catalogConnectionLoss) Error() string     { return "connection lost before sending catalog query" }
func (catalogConnectionLoss) SafeToRetry() bool { return true }

func TestOrderIndexCatalog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, catalog string
		retry         bool
		wantErr       bool
		warnings      int
	}{
		{name: "missing", catalog: "[]", wantErr: true},
		{name: "wrong expression columns", catalog: `[{"expression":"({FUNCEXPR :funcid 2085 :args ` +
			`({COALESCEEXPR :args ({VAR :varattno 5} {VAR :varattno 4})} <> <>)})", "key":"4", "topic":"5"}]`, wantErr: true},
		{name: "uncertain after retry", catalog: `[{}]`, retry: true, warnings: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			queries := 0
			ready := readyRows(nil, 0)
			db, fake := testhelpers.NewFakeSQL(t, func(query string, args []any) testhelpers.FakeSQLReply {
				if strings.Contains(query, "FROM pg_catalog.pg_index") {
					queries++
					if tc.retry && queries == 1 {
						return testhelpers.FakeSQLReply{Err: catalogConnectionLoss{}}
					}
					return testhelpers.FakeSQLReply{Columns: []string{"indexes"}, Rows: [][]driver.Value{{tc.catalog}}}
				}
				if strings.HasPrefix(query, "SELECT id,") {
					return ready(query, args)
				}
				return ok(query, args)
			})
			var log bytes.Buffer
			store, err := sqldb.New(db, sqldb.DialectPostgres, sqldb.WithKeyOrder(), sqldb.WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
			require.NoError(t, err)
			err = store.EnsureSchema(ctx)
			if tc.wantErr {
				require.ErrorIs(t, err, coreerrs.ErrFailedPrecondition)
				require.ErrorContains(t, err, "CREATE INDEX ON")
				_, err = store.FetchUnprocessedEvents(ctx, 1)
				require.ErrorIs(t, err, coreerrs.ErrFailedPrecondition)
				require.Equal(t, 2, queries)
				require.Equal(t, 1, fake.Rollbacks())
				return
			}
			require.NoError(t, err)
			require.Equal(t, 2, queries, "EnsureSchema must retry the catalog query")
			for range 2 {
				_, err = store.FetchUnprocessedEvents(ctx, 1)
				require.NoError(t, err)
			}
			require.Equal(t, 2, queries, "claims must reuse the EnsureSchema verification")
			require.NoError(t, store.EnsureSchema(ctx))
			require.Equal(t, tc.warnings, strings.Count(log.String(), "slow ordered claims"))
		})
	}
}

func TestOrderIndexRecognizesDocumentedPredicate(t *testing.T) {
	t.Parallel()
	// PostgreSQL 17 nodeToString shape with native little-endian Datum bytes.
	const expression = `({FUNCEXPR :funcid 2085 :args ({COALESCEEXPR :args ({VAR :varattno 4} {VAR :varattno 3})}
		{CONST :consttype 23 :constisnull false :constvalue 4 [ 1 0 0 0 0 0 0 0 ]}
		{CONST :consttype 23 :constisnull false :constvalue 4 [ -1 0 0 0 0 0 0 0 ]})})`
	const predicate = `({SCALARARRAYOPEXPR :opno 98 :useOr true :inputcollid 100 :args (
		{RELABELTYPE :resulttype 25 :arg {VAR :varattno 6}}
		{ARRAYCOERCEEXPR :resulttype 1009 :elemexpr {RELABELTYPE :resulttype 25 :arg {CASETESTEXPR}}
			:arg {ARRAYEXPR :multidims false :elements (
				{CONST :consttype 1043 :constisnull false :constvalue 11 [ 44 0 0 0 112 101 110 100 105 110 103 ]}
				{CONST :consttype 1043 :constisnull false :constvalue 15 [ 60 0 0 0 105 110 45 112 114 111 103 114 101 115 115 ]}
				{CONST :consttype 1043 :constisnull false :constvalue 10 [ 40 0 0 0 102 97 105 108 101 100 ]})}})})`
	for _, tc := range []struct {
		name, predicate string
		warn            bool
	}{
		{name: "documented", predicate: predicate},
		{name: "other column", predicate: strings.Replace(predicate, ":varattno 6", ":varattno 7", 1), warn: true},
		{name: "other status", predicate: strings.Replace(predicate, "112 101 110", "112 101 111", 1), warn: true},
		{name: "unknown format", predicate: "(future-node)", warn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			catalog, err := json.Marshal([]map[string]string{{
				"expression": expression, "predicate": tc.predicate, "key": "4", "topic": "3", "status": "6", "collation": "100",
			}})
			require.NoError(t, err)
			db, _ := testhelpers.NewFakeSQL(t, withOrderIndexCatalog(string(catalog), ok))
			var log bytes.Buffer
			store, err := sqldb.New(db, sqldb.DialectPostgres, sqldb.WithKeyOrder(), sqldb.WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
			require.NoError(t, err)
			require.NoError(t, store.EnsureSchema(t.Context()))
			require.Equal(t, tc.warn, strings.Contains(log.String(), "slow ordered claims"))
		})
	}
}
