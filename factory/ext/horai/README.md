# factory

```go
import "github.com/altessa-s/go-atlas/factory/ext/horai"
```

Package `factory` builds a [go-horai](https://github.com/altessa-s/go-horai) `scheduler.Scheduler` from configuration. `SchedulerBuilder` uses
deferred error accumulation — errors from any step are collected and returned at `Build(ctx)` time. The caller starts and stops the scheduler.

## Quick Start

```go
sched, err := factory.New(cfg.Scheduler).
    UseLogger(logger).
    UseStorage(schedulerconfig.StorageTypeMongo, mongofactory.Builder(db)).
    UseLeaderElector(elector).
    Build(ctx)
```

The builder maps every `schedulerconfig.Config` field to a scheduler option, including `instanceID` → `scheduler.WithInstanceID` (empty keeps the
per-process random ID) and `heartbeatInterval` → `scheduler.WithHeartbeatInterval` (default 5s; the instance record expires after three intervals).

Register a custom backend name with `UseStorage`. Before standalone validation or config loading, call
`cfg.Storage.SetRegisteredTypes(b.RegisteredStorageTypes())`.

## Supported Storage Backends

| Type     | Backend                                                | Requires                                                                                |
|----------|--------------------------------------------------------|-----------------------------------------------------------------------------------------|
| `memory` | In-process (default)                                   | —                                                                                       |
| `mongo`  | MongoDB                                                | `UseStorage("mongo", mongofactory.Builder(db))` from [`factory/ext/horai/mongo`](mongo)     |
| `redis`  | Redis                                                  | `UseStorage("redis", redisfactory.Builder(client))` from [`factory/ext/horai/redis`](redis) |
| `sqldb`  | PostgreSQL / MySQL / MariaDB (`storage.sqldb.dialect`) | `UseSQLDB`                                                                              |

`historyStorage` moves execution history to a backend of its own (`scheduler.WithHistoryStore`); task state stays in `storage`.

| Type         | Backend                                                 | Requires                                                                                                 |
|--------------|---------------------------------------------------------|----------------------------------------------------------------------------------------------------------|
| `clickhouse` | ClickHouse table; a zero `ttl` takes `historyRetention` | `UseHistoryStorage("clickhouse", chfactory.Builder(conn))` from [`factory/ext/horai/clickhouse`](clickhouse) |

## Methods

### Constructor

| Method | Description |
|--------|-------------|
| `New(cfg)` | Creates a `SchedulerBuilder` for the given scheduler config |

### Dependencies

| Method              | Description                                                                                                                                                                                                                                                                             |
|---------------------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `UseLogger`         | Sets the logger for the builder and all created components                                                                                                                                                                                                                              |
| `UseDefaultLogger`  | Sets the logger to `slog.Default()`                                                                                                                                                                                                                                                     |
| `UseMeter`          | Sets the `metrics.Meter` for the `scheduler_*` metrics                                                                                                                                                                                                                                  |
| `UseReadinessProbe` | Sets the readiness probe that gates dispatch (`scheduler.WithReadiness`)                                                                                                                                                                                                                |
| `UseLeaderElector`  | Sets the leader elector for distributed scheduling                                                                                                                                                                                                                                      |
| `UseStorage`        | Registers the `StorageFunc` of a task storage type the builder does not build (`mongo`, `redis`); a configured `storage` type without one fails at `Build` naming the package to add                                                                                                    |
| `UseSQLDB`          | Sets the `*sql.DB` handle for SQL storage backends (set `storage.sqldb.ensureSchema: true` to create the schema during `Build`; otherwise create it first: `EnsureSchema` on a `sqldb.New` storage with the same handle, dialect and tables, or migrations)                             |
| `UseHistoryStorage` | Registers the `HistoryStorageBuilder` of a history storage type; a configured `historyStorage` type without one fails at `Build` naming the package to add                                                                                                                              |

### Terminal

| Method | Description |
|--------|-------------|
| `Build(ctx)` | `BuildStores` + `BuildWith`: assembles and returns the scheduler; `ctx` bounds the schema/index creation |
| `BuildStores(ctx)` | Builds the task store and the history store (`Stores`) without a scheduler; same types, tables and schema provisioning as `Build`; no stores are returned on error |
| `BuildWith(ctx, stores)` | Assembles the scheduler over given `Stores`; always passes `scheduler.WithHistoryStore(stores.History)` |
| `BuildController(ctx)` | Builds the stores and a `control.Controller` for a separate API process; fails with `ErrUnsupported` for memory storage |

`NewController(stores, logger)` is a package function: it builds a `control.Controller` over `stores.Tasks`, which must implement `horai.ControlStore`
(otherwise an error matching `corefactory.ErrUnsupported` that names the store type).

`Stores` has two fields: `Tasks` (`horai.Store`) and `History` (`horai.HistoryStore`). `History` is never nil: it is the `historyStorage` store, or
`Tasks` itself when that section is absent (`horai.Store` embeds `horai.HistoryStore`). A history store that implements `horai.LatestHistoryReader`
serves the latest entry of many tasks in one call.

## One process, both roles

The memory storage lives inside one process, so a process that runs the scheduler and manages tasks builds the stores once and shares them:

```go
b := factory.New(cfg.Scheduler).UseLogger(logger)

stores, err := b.BuildStores(ctx)
if err != nil {
    return err
}

sched, err := b.BuildWith(ctx, stores)
controller, err := factory.NewController(stores, logger)
```

## API role in a separate process

An API process manages tasks and reads status through a `control.Controller`; a worker process runs the scheduler. Both are built from the same
`cfg.Scheduler`, so they agree on the three SQL tables (`tasksTable`, `historyTable`, `instancesTable`) and the history backend.

```go
// API role
controller, stores, err := factory.New(cfg.Scheduler).
    UseLogger(logger).
    UseSQLDB(db).
    UseHistoryStorage(schedulerconfig.HistoryStorageTypeClickHouse, chfactory.Builder(conn)).
    BuildController(ctx)
if err != nil {
    return err
}

state, err := controller.Pause(ctx, "nightly-report", revision)

// Latest run of many tasks, when the history store supports it.
if reader, ok := stores.History.(horai.LatestHistoryReader); ok {
    latest, err := reader.LatestHistory(ctx, []string{"nightly-report"})
}

// Worker role
sched, err := factory.New(cfg.Scheduler).UseSQLDB(db).UseHistoryStorage(/* same registrations */).Build(ctx)
```

`BuildController` fails with an error matching `corefactory.ErrUnsupported` for the memory storage (it works only within one process) and for a task
store without `horai.ControlStore`. A nil configuration and errors accumulated by fluent methods behave as in `Build`.

`storage.sqldb.ensureSchema` may be set in both roles: go-horai's `EnsureSchema` is idempotent and safe to run concurrently (on PostgreSQL the DDL
runs in one transaction under advisory locks on the table names; MySQL probes and rechecks after a failed statement).

## Concurrency

`BuildLimitFunc` converts the [concurrency schema](../../../config/scheduler) into a limit function. A static limit of zero selects the scheduler
default.

## Page tokens

go-horai leaves cursor signing to the transport: the `paging` section is consumed by the gRPC handler
([`scheduler`](../../../transport/grpc/handlers/scheduler)), built with `pagetokenfactory.New(cfg.Paging).Build()` and passed to `scheduler.New`.
