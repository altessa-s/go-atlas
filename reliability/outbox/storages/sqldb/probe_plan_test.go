// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package sqldb_test

import (
	"bytes"
	"database/sql/driver"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers"
	"github.com/altessa-s/go-atlas/reliability/outbox"
	"github.com/altessa-s/go-atlas/reliability/outbox/storages/sqldb"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

func TestProbePlanFailureDoesNotMaskClaims(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	var explains int
	failExplain := true
	pending := readyRows([][]driver.Value{
		{[]byte("head"), []byte("topic"), []byte("key"), nil, int64(0), nil, time.Now(), nil, nil, nil, int64(1)},
	}, 1)
	respond := withUsableProbe(func(query string, args []any) testhelpers.FakeSQLReply {
		if strings.HasPrefix(query, "SELECT candidate.id") {
			return testhelpers.FakeSQLReply{Columns: []string{"id"}, Rows: [][]driver.Value{{"head"}}}
		}
		return pending(query, args)
	})
	db, _ := testhelpers.NewFakeSQL(t, func(query string, args []any) testhelpers.FakeSQLReply {
		if strings.HasPrefix(query, explainClaim) {
			explains++
			if failExplain {
				return testhelpers.FakeSQLReply{Err: errBoom}
			}
		}
		return respond(query, args)
	})
	store, err := sqldb.New(db, sqldb.DialectPostgres, sqldb.WithKeyOrder(),
		sqldb.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	require.NoError(t, err)
	err = store.EnsureSchema(t.Context())
	require.ErrorIs(t, err, errBoom)
	require.NotErrorIs(t, err, coreerrs.ErrFailedPrecondition)

	for range 2 {
		events, err := store.FetchUnprocessedEvents(t.Context(), 1)
		require.NoError(t, err)
		require.Len(t, events, 1)
		require.Equal(t, outbox.StatusInProgress, events[0].Status)
		require.Equal(t, "head", events[0].Id)
	}
	require.Equal(t, 3, explains, "ordinary errors leave the check eligible for retry")
	require.Equal(t, 1, strings.Count(logs.String(), "could not explain outbox predecessor probe"))
	require.Contains(t, logs.String(), "boom")

	failExplain = false
	for range 2 {
		_, err := store.FetchUnprocessedEvents(t.Context(), 1)
		require.NoError(t, err)
	}
	require.Equal(t, 4, explains, "a successful check is cached")
}
