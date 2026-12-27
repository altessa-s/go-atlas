// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-horai/storage/memory"

	"github.com/altessa-s/go-atlas/factory/ext/horai"

	schedulerconfig "github.com/altessa-s/go-atlas/config/scheduler"
	horai "github.com/altessa-s/go-horai"
)

// heartbeatLifetime builds a scheduler with the given heartbeat interval over
// a control-capable store, starts it and returns how long the published
// instance record stays alive, in seconds.
func heartbeatLifetime(t *testing.T, interval time.Duration) int64 {
	t.Helper()

	store, err := memory.New()
	require.NoError(t, err)

	cfg := schedulerconfig.Default()
	cfg.HeartbeatInterval = interval
	cfg.Storage = &schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeRedis}

	build := func(context.Context, *schedulerconfig.Config) (horai.Store, error) {
		return wrappedStore{store}, nil
	}

	s, err := factory.New(&cfg).UseStorage(schedulerconfig.StorageTypeRedis, build).Build(t.Context())
	require.NoError(t, err)
	require.NoError(t, s.Start(t.Context()))
	t.Cleanup(func() { require.NoError(t, s.Stop(context.Background())) })

	for state, err := range store.Instances(t.Context()) {
		require.NoError(t, err)

		return state.ExpiresAt - state.HeartbeatAt
	}

	t.Fatal("no instance record was published")

	return 0
}

func TestBuildHeartbeatInterval(t *testing.T) {
	t.Parallel()

	t.Run("default", func(t *testing.T) {
		t.Parallel()
		require.EqualValues(t, 3*5, heartbeatLifetime(t, schedulerconfig.Default().HeartbeatInterval))
	})

	t.Run("configured", func(t *testing.T) {
		t.Parallel()
		require.EqualValues(t, 3*20, heartbeatLifetime(t, 20*time.Second))
	})
}
