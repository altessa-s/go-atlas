// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package factory

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/altessa-s/go-horai/scheduler"

	"github.com/altessa-s/go-atlas-core/collections/slices"
	"github.com/altessa-s/go-atlas-core/types/nilcheck"
	"github.com/altessa-s/go-atlas/observability/metrics"

	corecontext "github.com/altessa-s/go-atlas-core/context"
	schedulerconfig "github.com/altessa-s/go-atlas/config/scheduler"
	corefactory "github.com/altessa-s/go-atlas/factory/core"
	horai "github.com/altessa-s/go-horai"
	memorystorage "github.com/altessa-s/go-horai/storage/memory"
	sqlstorage "github.com/altessa-s/go-horai/storage/sqldb"
)

// SchedulerBuilder assembles a go-horai [scheduler.Scheduler] step by step using a fluent API.
// Create instances with [New]. Errors are accumulated and reported at [SchedulerBuilder.Build] time.
// The builder is not safe for concurrent use.
//
// The builder builds the memory and sqldb task storages. The MongoDB and Redis
// ones register their [StorageFunc] with [SchedulerBuilder.UseStorage] from
// factory/ext/horai/mongo and
// factory/ext/horai/redis.
//
// The builder builds no history storage of its own: the ClickHouse one
// registers its [HistoryStorageBuilder] with [SchedulerBuilder.UseHistoryStorage]
// from factory/ext/horai/clickhouse.
type SchedulerBuilder struct {
	corefactory.Base
	cfg  *schedulerconfig.Config
	errs []error

	leaderElector  horai.LeaderElector
	collector      metrics.Meter
	readinessProbe func() bool
	sqlDB          *sql.DB
	storages       map[schedulerconfig.StorageType]StorageFunc
	histories      map[schedulerconfig.HistoryStorageType]HistoryStorageBuilder
}

// StorageFunc creates the task storage of one storage type from the scheduler
// configuration.
type StorageFunc func(ctx context.Context, cfg *schedulerconfig.Config) (horai.Store, error)

// HistoryStorageBuilder creates the history storage of one history storage
// type from the scheduler configuration.
type HistoryStorageBuilder func(ctx context.Context, cfg *schedulerconfig.Config) (horai.HistoryStore, error)

// New creates a [SchedulerBuilder] for the given scheduler config.
// Config can be nil — the error surfaces at [SchedulerBuilder.Build] time.
func New(cfg *schedulerconfig.Config) *SchedulerBuilder {
	return &SchedulerBuilder{
		Base: corefactory.NewBase(slog.New(slog.DiscardHandler)),
		cfg:  cfg,
	}
}

// Stores holds the task store and the history store of one scheduler
// configuration. A process that runs the scheduler and manages tasks passes the
// same Stores to [SchedulerBuilder.BuildWith] and [NewController], so both see
// one set of stores.
type Stores struct {
	// Tasks is the task store selected by the storage section.
	Tasks horai.Store

	// History is the store the scheduler records executions to and history
	// readers query. It is the store of the historyStorage section, or Tasks
	// when that section is absent. It is never nil in Stores returned by
	// [SchedulerBuilder.BuildStores].
	History horai.HistoryStore
}

// BuildStores creates the task store and the history store from the
// configuration without creating a scheduler. It applies the storage types,
// registered functions, table names and schema provisioning that
// [SchedulerBuilder.Build] uses, so processes built from the same configuration
// agree on tables and history backend. Errors from fluent methods are
// accumulated and reported here via [errors.Join]. No stores are returned on
// error. The caller owns the underlying clients and connections.
//
// When the SQL storage has ensureSchema set, BuildStores creates the schema.
// That is safe to run from several processes at once: go-horai's EnsureSchema
// is idempotent and safe to run concurrently.
func (b *SchedulerBuilder) BuildStores(ctx context.Context) (Stores, error) {
	if err := corefactory.JoinErrors(b.errs); err != nil {
		return Stores{}, err
	}

	if b.cfg == nil {
		return Stores{}, corefactory.ErrConfigRequired
	}

	tasks, err := b.createStorageFromConfig(ctx)
	if err != nil {
		return Stores{}, err
	}

	var history horai.HistoryStore = tasks
	if b.cfg.HistoryStorage != nil {
		if history, err = b.createHistoryStorageFromConfig(ctx); err != nil {
			return Stores{}, err
		}
	}

	return Stores{Tasks: tasks, History: history}, nil
}

// Build assembles the scheduler over the stores of [SchedulerBuilder.BuildStores].
// Errors from fluent methods are accumulated and reported here via
// [errors.Join]. The caller starts and stops it.
//
// A process that also manages tasks through a controller builds the stores once
// with BuildStores and passes them to [SchedulerBuilder.BuildWith] and
// [NewController].
func (b *SchedulerBuilder) Build(ctx context.Context) (*scheduler.Scheduler, error) {
	stores, err := b.BuildStores(ctx)
	if err != nil {
		return nil, err
	}

	return b.BuildWith(ctx, stores)
}

// BuildWith assembles the scheduler over the given stores, which must come from
// [SchedulerBuilder.BuildStores] of the same configuration. The scheduler
// records executions to stores.History. Errors from fluent methods are
// accumulated and reported here via [errors.Join]. The caller starts and stops
// the scheduler.
func (b *SchedulerBuilder) BuildWith(_ context.Context, stores Stores) (*scheduler.Scheduler, error) {
	if err := corefactory.JoinErrors(b.errs); err != nil {
		return nil, err
	}

	if b.cfg == nil {
		return nil, corefactory.ErrConfigRequired
	}

	if err := b.RequireDependency(stores.Tasks, "task store"); err != nil {
		return nil, err
	}

	history := stores.History
	if nilcheck.IsNil(history) {
		history = stores.Tasks
	}

	concurrencyOpts, err := b.concurrencyOptions()
	if err != nil {
		return nil, err
	}

	opts := []scheduler.Option{
		scheduler.WithLogger(b.Logger()),
		scheduler.WithTickInterval(b.cfg.TickInterval),
		scheduler.WithHistoryRetention(b.cfg.HistoryRetention),
		scheduler.WithReservedHighPrioritySlots(b.cfg.Concurrency.ReservedHighPrioritySlots),
		scheduler.WithStaleTaskTimeout(b.cfg.StaleTaskTimeout),
		scheduler.WithHeartbeatInterval(b.cfg.HeartbeatInterval),
		scheduler.WithInstanceID(b.cfg.InstanceID),
		scheduler.WithMetrics(newMetrics(b.collector)),
		scheduler.WithHistoryStore(history),
	}
	opts = slices.AppendIf(opts, nilcheck.IsNotNil(b.leaderElector), scheduler.WithLeaderElector(b.leaderElector))
	opts = slices.AppendIf(opts, b.readinessProbe != nil, scheduler.WithReadiness(horai.ReadinessFunc(b.readinessProbe)))
	opts = append(opts, concurrencyOpts...)

	s, err := scheduler.New(stores.Tasks, opts...)
	if err != nil {
		return nil, b.WrapError(err, "create scheduler")
	}
	return s, nil
}

// createStorageFromConfig creates the task storage selected by the
// configuration: memory (the default) or sqldb, or the one registered for
// its type.
func (b *SchedulerBuilder) createStorageFromConfig(ctx context.Context) (horai.Store, error) {
	if b.cfg.Storage == nil {
		return b.createMemoryStorage()
	}

	if b.cfg.Storage.Type == schedulerconfig.StorageTypeMemory || b.cfg.Storage.Type == "" {
		return b.createMemoryStorage()
	}
	if b.cfg.Storage.Type == schedulerconfig.StorageTypeSQL {
		if err := b.RequireDependency(b.sqlDB, "sql database"); err != nil {
			return nil, err
		}
		return b.createSQLStorage(ctx)
	}
	if build, ok := b.storages[b.cfg.Storage.Type]; ok {
		return build(ctx, b.cfg)
	}
	switch b.cfg.Storage.Type {
	case schedulerconfig.StorageTypeMongo:
		return nil, corefactory.Errorf(corefactory.ErrNotRegistered, "scheduler storage %q is not registered: add factory/ext/horai/mongo "+
			"with UseStorage(%q, mongofactory.Builder(db))", b.cfg.Storage.Type, b.cfg.Storage.Type)
	case schedulerconfig.StorageTypeRedis:
		return nil, corefactory.Errorf(corefactory.ErrNotRegistered, "scheduler storage %q is not registered: add factory/ext/horai/redis "+
			"with UseStorage(%q, redisfactory.Builder(client))", b.cfg.Storage.Type, b.cfg.Storage.Type)
	default:
		return nil, corefactory.Errorf(corefactory.ErrUnsupported, "unsupported storage type: %s", b.cfg.Storage.Type)
	}
}

// createMemoryStorage creates the in-process task storage.
func (b *SchedulerBuilder) createMemoryStorage() (*memorystorage.Store, error) {
	maxHistory := schedulerconfig.DefaultStorageMemoryConfig().MaxHistoryPerTask
	if b.cfg.Storage != nil && b.cfg.Storage.Memory != nil {
		maxHistory = b.cfg.Storage.Memory.MaxHistoryPerTask
	}
	return memorystorage.New(memorystorage.WithMaxHistoryPerTask(maxHistory))
}

// ensureTimeout bounds the schema or index creation of a storage at startup.
const ensureTimeout = 30 * time.Second

// ensure runs a schema or index creation step within [ensureTimeout].
func (b *SchedulerBuilder) ensure(ctx context.Context, op string, fn func(context.Context) error) error {
	ctx, cancel := corecontext.WithMaxTimeout(ctx, ensureTimeout)
	defer cancel()
	if err := fn(ctx); err != nil {
		return b.WrapError(err, op)
	}
	return nil
}

// createSQLStorage creates the database/sql task storage, ensuring its schema
// when configured.
func (b *SchedulerBuilder) createSQLStorage(ctx context.Context) (*sqlstorage.Store, error) {
	if b.cfg.Storage.SQL == nil {
		return nil, corefactory.ErrConfigRequired
	}

	storage, err := sqlstorage.New(b.sqlDB, sqlstorage.Dialect(b.cfg.Storage.SQL.Dialect),
		sqlstorage.WithTasksTable(b.cfg.Storage.SQL.TasksTable),
		sqlstorage.WithHistoryTable(b.cfg.Storage.SQL.HistoryTable),
		sqlstorage.WithInstancesTable(b.cfg.Storage.SQL.InstancesTable),
	)
	if err != nil || !b.cfg.Storage.SQL.EnsureSchema {
		return storage, err
	}
	if err := b.ensure(ctx, "ensure scheduler schema", storage.EnsureSchema); err != nil {
		return nil, err
	}
	return storage, nil
}

// createHistoryStorageFromConfig creates the history storage registered for
// the configured history storage type.
func (b *SchedulerBuilder) createHistoryStorageFromConfig(ctx context.Context) (horai.HistoryStore, error) {
	typ := b.cfg.HistoryStorage.Type
	build, ok := b.histories[typ]
	if ok {
		return build(ctx, b.cfg)
	}
	if typ == schedulerconfig.HistoryStorageTypeClickHouse {
		return nil, corefactory.Errorf(corefactory.ErrNotRegistered, "history storage %q is not registered: add factory/ext/horai/clickhouse "+
			"with UseHistoryStorage(%q, chfactory.Builder(conn))", typ, typ)
	}
	return nil, corefactory.Errorf(corefactory.ErrUnsupported, "unsupported history storage type: %s", typ)
}

// concurrencyOptions maps the concurrency strategy: a static limit, or a
// limit function evaluated on every tick.
func (b *SchedulerBuilder) concurrencyOptions() ([]scheduler.Option, error) {
	if b.cfg.Concurrency.Strategy == schedulerconfig.ConcurrencyStatic || b.cfg.Concurrency.Strategy == "" {
		return []scheduler.Option{
			scheduler.WithMaxConcurrentTasks(b.cfg.Concurrency.MaxTasks),
		}, nil
	}

	limitFunc, err := BuildLimitFunc(b.cfg.Concurrency.Concurrency)
	if err != nil {
		return nil, err
	}

	return []scheduler.Option{
		scheduler.WithConcurrencyLimit(limitFunc),
	}, nil
}
