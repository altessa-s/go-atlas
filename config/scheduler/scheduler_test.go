// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package schedulerconfig_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-nomos/loader"

	pagingconfig "github.com/altessa-s/go-atlas/config/paging"
	schedulerconfig "github.com/altessa-s/go-atlas/config/scheduler"
)

// HistoryTTL used to carry `default:"-"`, which the loader parses as a
// duration and rejects, so any config with a storage.redis section failed to
// load. Zero now means "no expiry".
func TestSchedulerStorageRedisConfig_HistoryTTLLoads(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		yaml      string
		wantRedis bool
		wantTTL   time.Duration
	}{
		{
			name:      "RedisSectionOmitted",
			yaml:      "scheduler:\n  storage:\n    type: memory\n",
			wantRedis: false,
		},
		{
			name:      "HistoryTTLOmitted",
			yaml:      "scheduler:\n  storage:\n    type: redis\n    redis:\n      keyPrefix: jobs\n",
			wantRedis: true,
			wantTTL:   0,
		},
		{
			name:      "HistoryTTLZero",
			yaml:      "scheduler:\n  storage:\n    type: redis\n    redis:\n      historyTTL: \"0s\"\n",
			wantRedis: true,
			wantTTL:   0,
		},
		{
			name:      "HistoryTTLPositive",
			yaml:      "scheduler:\n  storage:\n    type: redis\n    redis:\n      historyTTL: \"1h\"\n",
			wantRedis: true,
			wantTTL:   time.Hour,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tc.yaml), 0o600))

			type wrapper struct {
				Scheduler schedulerconfig.Config `yaml:"scheduler"`
			}
			cfg := &wrapper{}
			_, err := loader.New(nil, loader.WithPath(path), loader.WithSkipEnv()).Load(cfg)
			require.NoError(t, err)

			require.NotNil(t, cfg.Scheduler.Storage)
			if !tc.wantRedis {
				require.Nil(t, cfg.Scheduler.Storage.Redis)
				return
			}
			require.NotNil(t, cfg.Scheduler.Storage.Redis)
			require.Equal(t, tc.wantTTL, cfg.Scheduler.Storage.Redis.HistoryTTL)
		})
	}
}

func TestSchedulerStorageSQLConfig(t *testing.T) {
	t.Parallel()

	t.Run("DefaultsLoad", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("scheduler:\n  storage:\n    type: sqldb\n    sqldb:\n      dialect: mysql\n"), 0o600))

		type wrapper struct {
			Scheduler schedulerconfig.Config `yaml:"scheduler"`
		}
		cfg := &wrapper{}
		_, err := loader.New(nil, loader.WithPath(path), loader.WithSkipEnv()).Load(cfg)
		require.NoError(t, err)
		require.NotNil(t, cfg.Scheduler.Storage.SQL)
		require.Equal(t, schedulerconfig.SQLDialectMySQL, cfg.Scheduler.Storage.SQL.Dialect)
		require.Equal(t, "scheduler_tasks", cfg.Scheduler.Storage.SQL.TasksTable)
		require.Equal(t, "scheduler_history", cfg.Scheduler.Storage.SQL.HistoryTable)
		require.Equal(t, "scheduler_instances", cfg.Scheduler.Storage.SQL.InstancesTable)
		require.NoError(t, cfg.Scheduler.Storage.Validate())
	})

	t.Run("Validation", func(t *testing.T) {
		t.Parallel()
		valid := schedulerconfig.DefaultStorageSQLConfig()
		storage := schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeSQL, SQL: &valid}
		require.NoError(t, storage.Validate())

		bad := valid
		bad.Dialect = "oracle"
		require.Error(t, (&schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeSQL, SQL: &bad}).Validate())

		noTable := valid
		noTable.TasksTable = ""
		require.Error(t, (&schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeSQL, SQL: &noTable}).Validate())

		noInstances := valid
		noInstances.InstancesTable = ""
		require.Error(t, (&schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeSQL, SQL: &noInstances}).Validate())
	})
}

func TestScheduler_InstanceID(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		yaml    string
		want    string
		wantErr bool
	}{
		{name: "Omitted", yaml: "scheduler:\n  tickInterval: 1s\n"},
		{name: "Set", yaml: "scheduler:\n  instanceID: pod-0\n", want: "pod-0"},
		{
			name:    "TooLong",
			yaml:    "scheduler:\n  instanceID: " + strings.Repeat("x", schedulerconfig.MaxSchedulerInstanceIDLength+1) + "\n",
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tc.yaml), 0o600))

			type wrapper struct {
				Scheduler schedulerconfig.Config `yaml:"scheduler"`
			}
			cfg := &wrapper{}
			_, err := loader.New(nil, loader.WithPath(path), loader.WithSkipEnv()).Load(cfg)
			require.NoError(t, err)

			if tc.wantErr {
				require.Error(t, cfg.Scheduler.Validate())
				return
			}
			require.Equal(t, tc.want, cfg.Scheduler.InstanceID)
			require.NoError(t, cfg.Scheduler.Validate())
		})
	}
}

func TestScheduler_HeartbeatInterval(t *testing.T) {
	t.Parallel()

	require.Equal(t, 5*time.Second, schedulerconfig.Default().HeartbeatInterval)

	for _, tc := range []struct {
		name    string
		yaml    string
		want    time.Duration
		wantErr bool
	}{
		{name: "Omitted", yaml: "scheduler:\n  tickInterval: 1s\n", want: 5 * time.Second},
		{name: "Set", yaml: "scheduler:\n  heartbeatInterval: 15s\n", want: 15 * time.Second},
		{name: "MinBound", yaml: "scheduler:\n  heartbeatInterval: 1s\n", want: time.Second},
		{name: "MaxBound", yaml: "scheduler:\n  heartbeatInterval: 5m\n", want: 5 * time.Minute},
		{name: "Zero", yaml: "scheduler:\n  heartbeatInterval: 0s\n", wantErr: true},
		{name: "Negative", yaml: "scheduler:\n  heartbeatInterval: -1s\n", wantErr: true},
		{name: "TooShort", yaml: "scheduler:\n  heartbeatInterval: 500ms\n", wantErr: true},
		{name: "TooLong", yaml: "scheduler:\n  heartbeatInterval: 6m\n", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tc.yaml), 0o600))

			type wrapper struct {
				Scheduler schedulerconfig.Config `yaml:"scheduler"`
			}
			cfg := &wrapper{}
			_, err := loader.New(nil, loader.WithPath(path), loader.WithSkipEnv()).Load(cfg)
			require.NoError(t, err)

			if tc.wantErr {
				require.Error(t, cfg.Scheduler.Validate())
				return
			}
			require.Equal(t, tc.want, cfg.Scheduler.HeartbeatInterval)
			require.NoError(t, cfg.Scheduler.Validate())
		})
	}
}

func TestSchedulerHistoryStorageConfig(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		yaml    string
		want    *schedulerconfig.HistoryStorageConfig
		wantErr bool
	}{
		{name: "Omitted", yaml: "scheduler:\n  tickInterval: 1s\n"},
		{
			name: "ClickHouseDefaults",
			yaml: "scheduler:\n  historyStorage:\n    type: clickhouse\n    clickhouse:\n      ensureSchema: true\n",
			want: &schedulerconfig.HistoryStorageConfig{
				Type: schedulerconfig.HistoryStorageTypeClickHouse,
				ClickHouse: &schedulerconfig.HistoryClickHouseConfig{
					TableName: "scheduler_history", Engine: "MergeTree", EnsureSchema: true,
				},
			},
		},
		{
			name: "ClickHouseSet",
			yaml: "scheduler:\n  historyStorage:\n    type: clickhouse\n    clickhouse:\n      tableName: runs\n      cluster: c1\n      ttl: 720h\n",
			want: &schedulerconfig.HistoryStorageConfig{
				Type: schedulerconfig.HistoryStorageTypeClickHouse,
				ClickHouse: &schedulerconfig.HistoryClickHouseConfig{
					TableName: "runs", Engine: "MergeTree", Cluster: "c1", TTL: 720 * time.Hour,
				},
			},
		},
		{name: "ClickHouseMissing", yaml: "scheduler:\n  historyStorage:\n    type: clickhouse\n", wantErr: true},
		{name: "UnknownType", yaml: "scheduler:\n  historyStorage:\n    type: mongo\n", wantErr: true},
		{
			name:    "NegativeTTL",
			yaml:    "scheduler:\n  historyStorage:\n    type: clickhouse\n    clickhouse:\n      ttl: -1h\n",
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tc.yaml), 0o600))

			type wrapper struct {
				Scheduler schedulerconfig.Config `yaml:"scheduler"`
			}
			cfg := &wrapper{}
			_, err := loader.New(nil, loader.WithPath(path), loader.WithSkipEnv()).Load(cfg)
			require.NoError(t, err)

			if tc.wantErr {
				require.Error(t, cfg.Scheduler.Validate())
				return
			}
			require.Equal(t, tc.want, cfg.Scheduler.HistoryStorage)
			require.NoError(t, cfg.Scheduler.Validate())
		})
	}
}

func TestConfig_ValidatePaging(t *testing.T) {
	t.Parallel()

	cfg := schedulerconfig.Default()
	require.NoError(t, cfg.Validate(), "paging is optional")
	cfg.Paging = &pagingconfig.Config{SigningKey: "short"}
	require.Error(t, cfg.Validate(), "a short signing key is refused")
	cfg.Paging.SigningKey = "0123456789abcdef0123456789abcdef"
	require.NoError(t, cfg.Validate())
	cfg.Paging.PreviousKeys = append(cfg.Paging.PreviousKeys, "short")
	require.Error(t, cfg.Validate(), "a short previous key is refused")
}
