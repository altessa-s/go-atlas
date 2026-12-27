// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package sqldb_test

import (
	"bytes"
	"context"
	"database/sql/driver"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers"
	"github.com/altessa-s/go-atlas/reliability/outbox"
	"github.com/altessa-s/go-atlas/reliability/outbox/storages/sqldb"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

func TestCanceledClaimDoesNotDelayProbe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var explains int
		db, _ := testhelpers.NewFakeSQL(t, func(query string, args []any) testhelpers.FakeSQLReply {
			if strings.HasPrefix(query, explainClaim) {
				explains++
			}
			return withUsableProbe(readyRows(nil, 0))(query, args)
		})
		// Reuse the canceled context on fresh stores to exercise both ready
		// arms of a select between the verification slot and cancellation.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for range 32 {
			store, err := sqldb.New(db, sqldb.DialectPostgres, sqldb.WithKeyOrder())
			require.NoError(t, err)
			_, err = store.FetchUnprocessedEvents(ctx, 1)
			require.ErrorIs(t, err, context.Canceled)
			_, err = store.FetchUnprocessedEvents(t.Context(), 1)
			require.NoError(t, err)
		}
		require.Equal(t, 32, explains, "each healthy claim probes immediately")
	})
}

func TestCancellationDuringExplainDoesNotDelayProbe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var explains int
		respond := withUsableProbe(readyRows(nil, 0))
		db, _ := testhelpers.NewFakeSQL(t, func(query string, args []any) testhelpers.FakeSQLReply {
			if strings.HasPrefix(query, explainClaim) {
				explains++
				if explains == 1 {
					cancel()
					return testhelpers.FakeSQLReply{Err: ctx.Err()}
				}
			}
			return respond(query, args)
		})
		store, err := sqldb.New(db, sqldb.DialectPostgres, sqldb.WithKeyOrder())
		require.NoError(t, err)
		_, err = store.FetchUnprocessedEvents(ctx, 1)
		require.ErrorIs(t, err, context.Canceled)
		_, err = store.FetchUnprocessedEvents(t.Context(), 1)
		require.NoError(t, err)
		require.Equal(t, 2, explains, "the next claim must verify immediately")
	})
}

func TestInconclusiveProbeIsCached(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		var explains int
		respond := readyRows(nil, 0)
		db, _ := testhelpers.NewFakeSQL(t, func(query string, args []any) testhelpers.FakeSQLReply {
			if strings.HasPrefix(query, explainClaim) {
				explains++
				return testhelpers.FakeSQLReply{Columns: []string{"QUERY PLAN"}, Rows: [][]driver.Value{{`[{"Plan":{}}]`}}}
			}
			return respond(query, args)
		})
		store, err := sqldb.New(db, sqldb.DialectPostgres, sqldb.WithKeyOrder(),
			sqldb.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
		require.NoError(t, err)
		_, err = store.FetchUnprocessedEvents(t.Context(), 1)
		require.NoError(t, err)
		time.Sleep(time.Minute)
		_, err = store.FetchUnprocessedEvents(t.Context(), 1)
		require.NoError(t, err)
		require.Equal(t, 1, strings.Count(logs.String(), "outbox predecessor index verification inconclusive"))
		require.Equal(t, 1, explains)
	})
}

func TestProbePlanFailureDoesNotMaskClaims(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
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
		require.Equal(t, 2, explains, "claims share the cooldown after an ordinary error")
		require.Equal(t, 1, strings.Count(logs.String(), "could not explain outbox predecessor probe"))
		require.Contains(t, logs.String(), "boom")

		failExplain = false
		time.Sleep(time.Minute - time.Nanosecond)
		_, err = store.FetchUnprocessedEvents(t.Context(), 1)
		require.NoError(t, err)
		require.Equal(t, 2, explains, "claims before the interval expires skip the check")
		time.Sleep(time.Nanosecond)
		for range 2 {
			_, err := store.FetchUnprocessedEvents(t.Context(), 1)
			require.NoError(t, err)
		}
		require.Equal(t, 3, explains, "validation retries after the interval and caches success")
	})
}
