// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package health_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas/internal/testhelpers"
	"github.com/altessa-s/go-atlas/observability/health"
)

// countingService registers a checker and a watcher for it: cycles only poll
// services that have watchers. The returned counter is zeroed after the
// subscription's own initial check.
func countingService(t *testing.T, c *health.Coordinator, name string) (calls, status *atomic.Int32) {
	t.Helper()

	calls, status = new(atomic.Int32), new(atomic.Int32)
	status.Store(int32(health.StatusServing))

	c.RegisterService(name, health.Func(func(context.Context) health.ServingStatus {
		calls.Add(1)

		return health.ServingStatus(status.Load())
	}))

	sub, err := c.Subscribe(t.Context(), name)
	require.NoError(t, err)
	t.Cleanup(sub.Close)

	calls.Store(0)

	return calls, status
}

func TestCheckInterval_RunsCyclePerInterval(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		c := health.New(health.WithCheckInterval(10*time.Second), health.WithStatusCacheTTL(0))
		defer c.Close()

		calls, _ := countingService(t, c, "db")
		before := calls.Load()

		require.NoError(t, c.RegisterHealthChecks(t.Context()))
		synctest.Wait()
		require.Equal(t, before+1, calls.Load(), "first cycle runs at registration")

		time.Sleep(10 * time.Second)
		synctest.Wait()
		require.Equal(t, before+2, calls.Load())

		time.Sleep(30 * time.Second)
		synctest.Wait()
		require.Equal(t, before+5, calls.Load())
	})
}

func TestCheckInterval_NotifiesWatchers(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		c := health.New(health.WithCheckInterval(5*time.Second), health.WithStatusCacheTTL(0))
		defer c.Close()

		_, status := countingService(t, c, "db")

		sub, err := c.Subscribe(t.Context(), "db")
		require.NoError(t, err)

		defer sub.Close()

		require.NoError(t, c.RegisterHealthChecks(t.Context()))
		synctest.Wait()

		status.Store(int32(health.StatusNotServing))
		time.Sleep(5 * time.Second)
		synctest.Wait()

		select {
		case got := <-sub.Updates():
			require.Equal(t, health.StatusNotServing, got)
		default:
			t.Fatal("watcher did not receive the status change")
		}
	})
}

func TestCheckInterval_CloseStopsLoop(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		c := health.New(health.WithCheckInterval(time.Second), health.WithStatusCacheTTL(0))
		calls, _ := countingService(t, c, "db")

		require.NoError(t, c.RegisterHealthChecks(t.Context()))
		synctest.Wait()

		c.Close()

		after := calls.Load()

		time.Sleep(time.Minute)
		synctest.Wait()
		require.Equal(t, after, calls.Load(), "no cycles after Close")

		// synctest.Test fails the bubble if the loop goroutine leaked.
		require.ErrorIs(t, c.RegisterHealthChecks(t.Context()), health.ErrCoordinatorShutdown)
	})
}

func TestCheckInterval_NoBusyLoop(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		c := health.New(health.WithCheckInterval(time.Hour), health.WithStatusCacheTTL(0))
		defer c.Close()

		calls, _ := countingService(t, c, "db")

		require.NoError(t, c.RegisterHealthChecks(t.Context()))
		synctest.Wait()
		require.Equal(t, int32(1), calls.Load())

		time.Sleep(30 * time.Minute)
		synctest.Wait()
		require.Equal(t, int32(1), calls.Load(), "idle between ticks")
	})
}

func TestCheckInterval_RegisterIsIdempotent(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		c := health.New(health.WithCheckInterval(time.Second), health.WithStatusCacheTTL(0))
		defer c.Close()

		calls, _ := countingService(t, c, "db")

		require.NoError(t, c.RegisterHealthChecks(t.Context()))
		require.NoError(t, c.RegisterHealthChecks(t.Context()))
		synctest.Wait()
		require.Equal(t, int32(1), calls.Load(), "second registration starts no second loop")
	})
}

func TestCheckInterval_ManualCycleStillAllowed(t *testing.T) {
	t.Parallel()

	c := health.New(health.WithCheckInterval(time.Hour))
	defer c.Close()

	require.NoError(t, c.RunHealthCheckCycle(t.Context()))
}

func TestCheckInterval_ConflictsWithScheduler(t *testing.T) {
	t.Parallel()

	c := health.New(
		health.WithCheckInterval(time.Second),
		health.WithScheduler(&testhelpers.MockTaskRegistrar{}),
		health.WithCheckSchedule("@every 1s"),
	)
	defer c.Close()

	require.ErrorIs(t, c.RegisterHealthChecks(t.Context()), health.ErrCheckModeConflict)
}

func TestCheckInterval_NonPositiveIgnored(t *testing.T) {
	t.Parallel()

	c := health.New(health.WithCheckInterval(0), health.WithCheckInterval(-time.Second))
	defer c.Close()

	require.NoError(t, c.RegisterHealthChecks(t.Context()), "no interval and no scheduler is a no-op")
	require.NoError(t, c.RunHealthCheckCycle(t.Context()))
}

func TestCheckInterval_SchedulerManagedStopsLoop(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		c := health.New(health.WithCheckInterval(time.Second), health.WithStatusCacheTTL(0))
		defer c.Close()

		calls, _ := countingService(t, c, "db")

		require.NoError(t, c.RegisterHealthChecks(t.Context()))
		synctest.Wait()

		_ = c.RegisterHealthCheckSchedulerFunc()

		time.Sleep(5 * time.Second)
		synctest.Wait()
		// The loop observes the managed guard on its next tick and exits; the
		// bubble verifies no goroutine is left behind once Close returns.
		require.Equal(t, int32(1), calls.Load())
	})
}
