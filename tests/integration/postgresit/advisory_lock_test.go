// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package postgresit_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/store/postgres"
	"github.com/altessa-s/go-atlas/tests/integration/internal/livebackend"
)

func TestAdvisoryLock(t *testing.T) {
	t.Parallel()

	target := livebackend.SQLTargets()[0]
	holder := target.Open(t)
	contender := target.Open(t)
	rollback := errors.New("roll back lock holder")

	for _, tc := range []struct {
		name       string
		hold       func(context.Context, string) error
		acquire    func(context.Context, string) error
		compatible bool
		endErr     error
	}{
		{name: "exclusive/exclusive/commit", hold: postgres.AdvisoryLock, acquire: postgres.AdvisoryLock},
		{name: "exclusive/exclusive/rollback", hold: postgres.AdvisoryLock, acquire: postgres.AdvisoryLock, endErr: rollback},
		{name: "exclusive/shared/commit", hold: postgres.AdvisoryLock, acquire: postgres.AdvisoryLockShared},
		{name: "exclusive/shared/rollback", hold: postgres.AdvisoryLock, acquire: postgres.AdvisoryLockShared, endErr: rollback},
		{name: "shared/exclusive/commit", hold: postgres.AdvisoryLockShared, acquire: postgres.AdvisoryLock},
		{name: "shared/exclusive/rollback", hold: postgres.AdvisoryLockShared, acquire: postgres.AdvisoryLock, endErr: rollback},
		{name: "shared/shared", hold: postgres.AdvisoryLockShared, acquire: postgres.AdvisoryLockShared, compatible: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			key := livebackend.UniqueName(t, "advisory_lock")
			var contenderDone chan error

			holderErr := postgres.WithTransaction(testCtx, holder, func(ctx context.Context) error {
				if err := tc.hold(ctx, key); err != nil {
					return err
				}
				if tc.compatible {
					// The contender must finish while the holder still owns its lock.
					return postgres.WithTransaction(testCtx, contender, func(other context.Context) error {
						return tc.acquire(other, key)
					})
				}

				pid := make(chan int, 1)
				contenderDone = make(chan error, 1)
				go func() {
					// Use the test context as the parent so this transaction owns a separate connection.
					contenderDone <- postgres.WithTransaction(testCtx, contender, func(other context.Context) error {
						tx, _, _ := postgres.Tx(other)
						var backendPID int
						if err := tx.QueryRowContext(other, "SELECT pg_backend_pid()").Scan(&backendPID); err != nil {
							return err
						}
						if err := tc.acquire(other, key+"/other"); err != nil {
							return fmt.Errorf("lock a different key while holder is active: %w", err)
						}
						pid <- backendPID
						return tc.acquire(other, key)
					})
				}()

				select {
				case backendPID := <-pid:
					tx, _, _ := postgres.Tx(ctx)
					if err := waitForAdvisoryLockWaiter(ctx, tx, backendPID); err != nil {
						return err
					}
					return tc.endErr
				case <-ctx.Done():
					return fmt.Errorf("contender did not acquire a different key before holder ended: %w", ctx.Err())
				}
			})
			if contenderDone != nil {
				select {
				case err := <-contenderDone:
					require.NoError(t, err, "contender failed to acquire locks")
				case <-testCtx.Done():
					t.Errorf("contender did not finish after holder ended: %v", testCtx.Err())
				}
			}
			require.ErrorIs(t, holderErr, tc.endErr, "lock holder ended unexpectedly")
		})
	}
}

func waitForAdvisoryLockWaiter(ctx context.Context, holder *sql.Tx, pid int) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		// PostgreSQL identifies the active blocker, so scheduling delays cannot look like lock contention.
		var blocked bool
		err := holder.QueryRowContext(ctx, "SELECT pg_backend_pid() = ANY(pg_blocking_pids($1))", pid).Scan(&blocked)
		if err != nil || blocked {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("contender never waited on the holder's key: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
