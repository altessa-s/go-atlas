// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory_test

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-horai/storage/memory"
	"github.com/altessa-s/go-horai/storage/sqldb"

	"github.com/altessa-s/go-atlas/factory/ext/horai"
	"github.com/altessa-s/go-atlas/internal/testhelpers"

	schedulerconfig "github.com/altessa-s/go-atlas/config/scheduler"
	corefactory "github.com/altessa-s/go-atlas/factory/core"
	horai "github.com/altessa-s/go-horai"
)

// narrowStore exposes the task persistence contract only, hiding the control
// ports of the store it wraps.
type narrowStore struct{ horai.Store }

func narrowBuilder(context.Context, *schedulerconfig.Config) (horai.Store, error) {
	store, err := memory.New()
	if err != nil {
		return nil, err
	}

	return narrowStore{store}, nil
}

func memoryHistoryBuilder(context.Context, *schedulerconfig.Config) (horai.HistoryStore, error) {
	return memory.New()
}

// newDB opens a handle that never connects: building a store performs no I/O.
func newDB(t *testing.T) *sql.DB {
	t.Helper()

	db := sql.OpenDB(noConn{})
	t.Cleanup(func() { _ = db.Close() })

	return db
}

func ensureSchemaConfig(tasks, history string) *schedulerconfig.Config {
	cfg := sqlConfig(schedulerconfig.SQLDialectPostgres)
	cfg.Storage.SQL.EnsureSchema = true
	cfg.Storage.SQL.TasksTable = tasks
	cfg.Storage.SQL.HistoryTable = history

	return cfg
}

// createdTables lists the tables of the CREATE TABLE statements the fake saw.
func createdTables(t *testing.T, fake *testhelpers.FakeSQL) []string {
	t.Helper()

	var tables []string

	for _, c := range fake.Calls() {
		rest, ok := strings.CutPrefix(c.Query, "CREATE TABLE IF NOT EXISTS ")
		if !ok {
			continue
		}

		name, _, _ := strings.Cut(rest, " ")
		tables = append(tables, name)
	}

	slices.Sort(tables)

	return tables
}

func TestBuildStorage(t *testing.T) {
	t.Parallel()

	t.Run("memory_without_history", func(t *testing.T) {
		t.Parallel()

		stores, err := factory.New(new(schedulerconfig.Default())).BuildStorage(t.Context())
		require.NoError(t, err)
		require.IsType(t, &memory.Store{}, stores.Tasks)
		require.Nil(t, stores.History)
	})

	t.Run("sql_tasks", func(t *testing.T) {
		t.Parallel()

		db := newDB(t)
		stores, err := factory.New(sqlConfig(schedulerconfig.SQLDialectMySQL)).UseSQLDB(db).BuildStorage(t.Context())
		require.NoError(t, err)
		require.IsType(t, &sqldb.Store{}, stores.Tasks)
		require.Nil(t, stores.History)
	})

	t.Run("sql_requires_db", func(t *testing.T) {
		t.Parallel()

		_, err := factory.New(sqlConfig(schedulerconfig.SQLDialectPostgres)).BuildStorage(t.Context())
		require.ErrorIs(t, err, corefactory.ErrDependencyRequired)
	})

	t.Run("registered_storage", func(t *testing.T) {
		t.Parallel()

		cfg := schedulerconfig.Default()
		cfg.Storage = &schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeRedis}

		stores, err := factory.New(&cfg).UseStorage(schedulerconfig.StorageTypeRedis, narrowBuilder).BuildStorage(t.Context())
		require.NoError(t, err)
		require.IsType(t, narrowStore{}, stores.Tasks)
	})

	t.Run("unregistered_storage", func(t *testing.T) {
		t.Parallel()

		cfg := schedulerconfig.Default()
		cfg.Storage = &schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeRedis}

		_, err := factory.New(&cfg).BuildStorage(t.Context())
		require.ErrorIs(t, err, corefactory.ErrNotRegistered)
	})

	t.Run("history_storage", func(t *testing.T) {
		t.Parallel()

		clickhouse := schedulerconfig.HistoryStorageTypeClickHouse
		stores, err := factory.New(historyConfig(clickhouse)).UseHistoryStorage(clickhouse, memoryHistoryBuilder).BuildStorage(t.Context())
		require.NoError(t, err)
		require.NotNil(t, stores.Tasks)
		require.IsType(t, &memory.Store{}, stores.History)
		require.NotSame(t, stores.Tasks, stores.History)
	})

	t.Run("history_error_propagates", func(t *testing.T) {
		t.Parallel()

		clickhouse := schedulerconfig.HistoryStorageTypeClickHouse
		failing := func(context.Context, *schedulerconfig.Config) (horai.HistoryStore, error) { return nil, errHistory }

		_, err := factory.New(historyConfig(clickhouse)).UseHistoryStorage(clickhouse, failing).BuildStorage(t.Context())
		require.ErrorIs(t, err, errHistory)
	})

	t.Run("accumulated_errors", func(t *testing.T) {
		t.Parallel()

		_, err := factory.New(new(schedulerconfig.Default())).UseStorage(schedulerconfig.StorageTypeRedis, nil).BuildStorage(t.Context())
		require.Error(t, err)
	})

	t.Run("nil_config", func(t *testing.T) {
		t.Parallel()

		_, err := factory.New(nil).BuildStorage(t.Context())
		require.ErrorIs(t, err, corefactory.ErrConfigRequired)
	})

	t.Run("ensure_schema_failure", func(t *testing.T) {
		t.Parallel()

		cfg := sqlConfig(schedulerconfig.SQLDialectMySQL)
		cfg.Storage.SQL.EnsureSchema = true

		_, err := factory.New(cfg).UseSQLDB(newDB(t)).BuildStorage(t.Context())
		require.ErrorIs(t, err, errNotConnected)
	})
}

// A scheduler role and a control role built from the same configuration must
// provision and address the same tables.
func TestBuildAndBuildStorageShareTables(t *testing.T) {
	t.Parallel()

	cfg := ensureSchemaConfig("ops.jobs", "ops.job_runs")

	schedulerDB, schedulerFake := testhelpers.NewFakeSQL(t, nil)
	_, err := factory.New(cfg).UseSQLDB(schedulerDB).Build(t.Context())
	require.NoError(t, err)

	storageDB, storageFake := testhelpers.NewFakeSQL(t, nil)
	_, err = factory.New(cfg).UseSQLDB(storageDB).BuildStorage(t.Context())
	require.NoError(t, err)

	fromBuild := createdTables(t, schedulerFake)
	require.Contains(t, fromBuild, `"ops"."jobs"`)
	require.Contains(t, fromBuild, `"ops"."job_runs"`)
	require.Equal(t, fromBuild, createdTables(t, storageFake))
}

func TestBuildController(t *testing.T) {
	t.Parallel()

	t.Run("memory", func(t *testing.T) {
		t.Parallel()

		controller, stores, err := factory.New(new(schedulerconfig.Default())).BuildController(t.Context())
		require.NoError(t, err)
		require.NotNil(t, controller)
		require.NotNil(t, stores.Tasks)
		require.Nil(t, stores.History)
	})

	t.Run("sql", func(t *testing.T) {
		t.Parallel()

		controller, stores, err := factory.New(sqlConfig(schedulerconfig.SQLDialectMySQL)).UseSQLDB(newDB(t)).BuildController(t.Context())
		require.NoError(t, err)
		require.NotNil(t, controller)
		require.IsType(t, &sqldb.Store{}, stores.Tasks)
	})

	t.Run("returns_history_store", func(t *testing.T) {
		t.Parallel()

		clickhouse := schedulerconfig.HistoryStorageTypeClickHouse

		controller, stores, err := factory.New(historyConfig(clickhouse)).
			UseHistoryStorage(clickhouse, memoryHistoryBuilder).
			BuildController(t.Context())
		require.NoError(t, err)
		require.NotNil(t, controller)
		require.IsType(t, &memory.Store{}, stores.History)
	})

	t.Run("unsupported_store", func(t *testing.T) {
		t.Parallel()

		cfg := schedulerconfig.Default()
		cfg.Storage = &schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeRedis}

		controller, stores, err := factory.New(&cfg).UseStorage(schedulerconfig.StorageTypeRedis, narrowBuilder).BuildController(t.Context())
		require.ErrorIs(t, err, corefactory.ErrUnsupported)
		require.ErrorContains(t, err, "narrowStore")
		require.Nil(t, controller)
		require.Equal(t, factory.Storage{}, stores)
	})

	t.Run("storage_error_propagates", func(t *testing.T) {
		t.Parallel()

		_, _, err := factory.New(sqlConfig(schedulerconfig.SQLDialectPostgres)).BuildController(t.Context())
		require.ErrorIs(t, err, corefactory.ErrDependencyRequired)
	})

	t.Run("accumulated_errors", func(t *testing.T) {
		t.Parallel()

		_, _, err := factory.New(new(schedulerconfig.Default())).UseStorage(schedulerconfig.StorageTypeRedis, nil).BuildController(t.Context())
		require.Error(t, err)
	})

	t.Run("nil_config", func(t *testing.T) {
		t.Parallel()

		_, _, err := factory.New(nil).BuildController(t.Context())
		require.ErrorIs(t, err, corefactory.ErrConfigRequired)
	})
}
