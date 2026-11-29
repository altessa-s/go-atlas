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
	schedtask "github.com/altessa-s/go-horai/task"
)

// controlBuilder builds a control-capable store that is not the in-process memory one.
func controlBuilder(context.Context, *schedulerconfig.Config) (horai.Store, error) {
	store, err := memory.New()
	if err != nil {
		return nil, err
	}

	return wrappedStore{store}, nil
}

// wrappedStore forwards every port of the store it wraps, control ports included.
type wrappedStore struct{ *memory.Store }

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

// historyBuilder returns a history storage builder and the store it last built.
func historyBuilder() (factory.HistoryStorageBuilder, func() horai.HistoryStore) {
	var built horai.HistoryStore

	build := func(context.Context, *schedulerconfig.Config) (horai.HistoryStore, error) {
		store, err := memory.New()
		if err != nil {
			return nil, err
		}

		built = store

		return store, nil
	}

	return build, func() horai.HistoryStore { return built }
}

// newDB opens a handle that never connects: building a store performs no I/O.
func newDB(t *testing.T) *sql.DB {
	t.Helper()

	db := sql.OpenDB(noConn{})
	t.Cleanup(func() { _ = db.Close() })

	return db
}

func ensureSchemaConfig(tasks, history, instances string) *schedulerconfig.Config {
	cfg := sqlConfig(schedulerconfig.SQLDialectPostgres)
	cfg.Storage.SQL.EnsureSchema = true
	cfg.Storage.SQL.TasksTable = tasks
	cfg.Storage.SQL.HistoryTable = history
	cfg.Storage.SQL.InstancesTable = instances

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

func TestBuildStores(t *testing.T) {
	t.Parallel()

	t.Run("memory_without_history", func(t *testing.T) {
		t.Parallel()

		stores, err := factory.New(new(schedulerconfig.Default())).BuildStores(t.Context())
		require.NoError(t, err)
		require.IsType(t, &memory.Store{}, stores.Tasks)
		require.Same(t, stores.Tasks, stores.History)
	})

	t.Run("sql_tasks", func(t *testing.T) {
		t.Parallel()

		db := newDB(t)
		stores, err := factory.New(sqlConfig(schedulerconfig.SQLDialectMySQL)).UseSQLDB(db).BuildStores(t.Context())
		require.NoError(t, err)
		require.IsType(t, &sqldb.Store{}, stores.Tasks)
		require.Same(t, stores.Tasks, stores.History)
	})

	t.Run("sql_requires_db", func(t *testing.T) {
		t.Parallel()

		_, err := factory.New(sqlConfig(schedulerconfig.SQLDialectPostgres)).BuildStores(t.Context())
		require.ErrorIs(t, err, corefactory.ErrDependencyRequired)
	})

	t.Run("registered_storage", func(t *testing.T) {
		t.Parallel()

		cfg := schedulerconfig.Default()
		cfg.Storage = &schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeRedis}

		stores, err := factory.New(&cfg).UseStorage(schedulerconfig.StorageTypeRedis, narrowBuilder).BuildStores(t.Context())
		require.NoError(t, err)
		require.IsType(t, narrowStore{}, stores.Tasks)
	})

	t.Run("unregistered_storage", func(t *testing.T) {
		t.Parallel()

		cfg := schedulerconfig.Default()
		cfg.Storage = &schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeRedis}

		_, err := factory.New(&cfg).BuildStores(t.Context())
		require.ErrorIs(t, err, corefactory.ErrNotRegistered)
	})

	t.Run("history_storage", func(t *testing.T) {
		t.Parallel()

		clickhouse := schedulerconfig.HistoryStorageTypeClickHouse
		build, built := historyBuilder()

		stores, err := factory.New(historyConfig(clickhouse)).UseHistoryStorage(clickhouse, build).BuildStores(t.Context())
		require.NoError(t, err)
		require.NotNil(t, stores.Tasks)
		require.NotNil(t, built())
		require.Same(t, built(), stores.History)
		require.NotSame(t, stores.Tasks, stores.History)
	})

	t.Run("history_error_propagates", func(t *testing.T) {
		t.Parallel()

		clickhouse := schedulerconfig.HistoryStorageTypeClickHouse
		failing := func(context.Context, *schedulerconfig.Config) (horai.HistoryStore, error) { return nil, errHistory }

		stores, err := factory.New(historyConfig(clickhouse)).UseHistoryStorage(clickhouse, failing).BuildStores(t.Context())
		require.ErrorIs(t, err, errHistory)
		require.Equal(t, factory.Stores{}, stores)
	})

	t.Run("accumulated_errors", func(t *testing.T) {
		t.Parallel()

		_, err := factory.New(new(schedulerconfig.Default())).UseStorage(schedulerconfig.StorageTypeRedis, nil).BuildStores(t.Context())
		require.Error(t, err)
	})

	t.Run("nil_config", func(t *testing.T) {
		t.Parallel()

		_, err := factory.New(nil).BuildStores(t.Context())
		require.ErrorIs(t, err, corefactory.ErrConfigRequired)
	})

	t.Run("ensure_schema_failure", func(t *testing.T) {
		t.Parallel()

		cfg := sqlConfig(schedulerconfig.SQLDialectMySQL)
		cfg.Storage.SQL.EnsureSchema = true

		_, err := factory.New(cfg).UseSQLDB(newDB(t)).BuildStores(t.Context())
		require.ErrorIs(t, err, errNotConnected)
	})
}

// All three tables follow the configuration, and Build and BuildStores
// provision the same set.
func TestSQLTablesFollowConfig(t *testing.T) {
	t.Parallel()

	cfg := ensureSchemaConfig("ops.jobs", "ops.job_runs", "ops.job_instances")
	want := []string{`"ops"."job_instances"`, `"ops"."job_runs"`, `"ops"."jobs"`}

	buildDB, buildFake := testhelpers.NewFakeSQL(t, nil)
	_, err := factory.New(cfg).UseSQLDB(buildDB).Build(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, createdTables(t, buildFake))

	storesDB, storesFake := testhelpers.NewFakeSQL(t, nil)
	_, err = factory.New(cfg).UseSQLDB(storesDB).BuildStores(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, createdTables(t, storesFake))
}

// One process running both roles builds the stores once: a task paused through
// the controller is visible to the scheduler.
func TestSharedMemoryStores(t *testing.T) {
	t.Parallel()

	builder := factory.New(new(schedulerconfig.Default()))

	stores, err := builder.BuildStores(t.Context())
	require.NoError(t, err)

	sched, err := builder.BuildWith(t.Context(), stores)
	require.NoError(t, err)

	controller, err := factory.NewController(stores, nil)
	require.NoError(t, err)

	err = sched.Register(t.Context(), schedtask.Config{
		ID:       "report",
		Schedule: "@every 1h",
		Func:     func(context.Context) error { return nil },
	})
	require.NoError(t, err)

	state, err := sched.Task(t.Context(), "report")
	require.NoError(t, err)

	paused, err := controller.Pause(t.Context(), "report", max(state.ConfigRevision, 1))
	require.NoError(t, err)
	require.Equal(t, horai.TaskStatusPaused, paused.Status)

	state, err = sched.Task(t.Context(), "report")
	require.NoError(t, err)
	require.Equal(t, horai.TaskStatusPaused, state.Status)
}

func TestBuildWith(t *testing.T) {
	t.Parallel()

	t.Run("requires_task_store", func(t *testing.T) {
		t.Parallel()

		_, err := factory.New(new(schedulerconfig.Default())).BuildWith(t.Context(), factory.Stores{})
		require.ErrorIs(t, err, corefactory.ErrDependencyRequired)
	})

	t.Run("nil_config", func(t *testing.T) {
		t.Parallel()

		_, err := factory.New(nil).BuildWith(t.Context(), factory.Stores{})
		require.ErrorIs(t, err, corefactory.ErrConfigRequired)
	})

	t.Run("accumulated_errors", func(t *testing.T) {
		t.Parallel()

		builder := factory.New(new(schedulerconfig.Default())).UseStorage(schedulerconfig.StorageTypeRedis, nil)

		_, err := builder.BuildWith(t.Context(), factory.Stores{})
		require.Error(t, err)
	})

	t.Run("history_defaults_to_tasks", func(t *testing.T) {
		t.Parallel()

		tasks, err := memory.New()
		require.NoError(t, err)

		sched, err := factory.New(new(schedulerconfig.Default())).BuildWith(t.Context(), factory.Stores{Tasks: tasks})
		require.NoError(t, err)
		require.NotNil(t, sched)
	})
}

func TestNewController(t *testing.T) {
	t.Parallel()

	t.Run("unsupported_store", func(t *testing.T) {
		t.Parallel()

		store, err := memory.New()
		require.NoError(t, err)

		controller, err := factory.NewController(factory.Stores{Tasks: narrowStore{store}}, nil)
		require.ErrorIs(t, err, corefactory.ErrUnsupported)
		require.ErrorContains(t, err, "narrowStore")
		require.Nil(t, controller)
	})

	t.Run("nil_task_store", func(t *testing.T) {
		t.Parallel()

		_, err := factory.NewController(factory.Stores{}, nil)
		require.ErrorIs(t, err, corefactory.ErrUnsupported)
	})
}

func TestBuildController(t *testing.T) {
	t.Parallel()

	t.Run("memory_is_unsupported", func(t *testing.T) {
		t.Parallel()

		controller, stores, err := factory.New(new(schedulerconfig.Default())).BuildController(t.Context())
		require.ErrorIs(t, err, corefactory.ErrUnsupported)
		require.Nil(t, controller)
		require.Equal(t, factory.Stores{}, stores)
	})

	t.Run("sql", func(t *testing.T) {
		t.Parallel()

		controller, stores, err := factory.New(sqlConfig(schedulerconfig.SQLDialectMySQL)).UseSQLDB(newDB(t)).BuildController(t.Context())
		require.NoError(t, err)
		require.NotNil(t, controller)
		require.IsType(t, &sqldb.Store{}, stores.Tasks)
		require.Same(t, stores.Tasks, stores.History)
	})

	t.Run("returns_history_store", func(t *testing.T) {
		t.Parallel()

		clickhouse := schedulerconfig.HistoryStorageTypeClickHouse
		build, built := historyBuilder()

		cfg := historyConfig(clickhouse)
		cfg.Storage = &schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeRedis}

		controller, stores, err := factory.New(cfg).
			UseStorage(schedulerconfig.StorageTypeRedis, controlBuilder).
			UseHistoryStorage(clickhouse, build).
			BuildController(t.Context())
		require.NoError(t, err)
		require.NotNil(t, controller)
		require.Same(t, built(), stores.History)
	})

	t.Run("unsupported_store", func(t *testing.T) {
		t.Parallel()

		cfg := schedulerconfig.Default()
		cfg.Storage = &schedulerconfig.StorageConfig{Type: schedulerconfig.StorageTypeRedis}

		controller, stores, err := factory.New(&cfg).UseStorage(schedulerconfig.StorageTypeRedis, narrowBuilder).BuildController(t.Context())
		require.ErrorIs(t, err, corefactory.ErrUnsupported)
		require.ErrorContains(t, err, "narrowStore")
		require.Nil(t, controller)
		require.Equal(t, factory.Stores{}, stores)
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
