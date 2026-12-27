// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package postgres_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers"
	"github.com/altessa-s/go-atlas/store/postgres"
)

func TestAdvisoryLockKey(t *testing.T) {
	t.Parallel()

	const want int64 = -91948667103783825
	require.Equal(t, want, postgres.AdvisoryLockKey("integration-kind/SMTP"))
}

func TestAdvisoryLockRequiresWriteTransaction(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		lock func(context.Context, string) error
	}{
		{name: "exclusive", lock: postgres.AdvisoryLock},
		{name: "shared", lock: postgres.AdvisoryLockShared},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, fake := testhelpers.NewFakeSQL(t, nil)
			lock := func(ctx context.Context) error { return tc.lock(ctx, "test") }

			require.ErrorIs(t, lock(t.Context()), postgres.ErrWriteTransactionRequired, "outside a transaction")
			require.ErrorIs(t, postgres.WithSnapshot(t.Context(), db, lock), postgres.ErrWriteTransactionRequired, "in a snapshot")

			var finished context.Context
			require.NoError(t, postgres.WithTransaction(t.Context(), db, func(ctx context.Context) error {
				finished = ctx
				return nil
			}))
			require.ErrorIs(t, lock(finished), postgres.ErrWriteTransactionRequired, "after commit")
			require.Empty(t, fake.Calls(), "SQL executed without an open write transaction")
		})
	}
}
