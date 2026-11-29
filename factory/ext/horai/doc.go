// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

// Package factory builds a github.com/altessa-s/go-horai [scheduler.Scheduler]
// and its storage backends from configuration, and reports the scheduler's
// observations as go-atlas metrics ([SchedulerBuilder.UseMeter]).
//
// [SchedulerBuilder] uses a fluent API with deferred error accumulation:
// errors from any step are collected and returned at [SchedulerBuilder.Build] time.
//
// [BuildLimitFunc] converts scheduler concurrency settings into a runtime limit function.
//
// Supported storage backends:
//
//   - In-memory (default) -- no external dependencies; suitable for development
//     and testing.
//   - MongoDB -- registered with [SchedulerBuilder.UseStorage] from
//     factory/ext/horai/mongo.
//   - Redis -- registered with [SchedulerBuilder.UseStorage] from
//     factory/ext/horai/redis.
//
// The historyStorage section moves execution history to a backend of its own:
//
//   - ClickHouse -- registered with [SchedulerBuilder.UseHistoryStorage] from
//     factory/ext/horai/clickhouse.
//
// # Usage
//
//	sched, err := factory.New(cfg).
//	    UseLogger(logger).
//	    UseLeaderElector(le).
//	    UseStorage(schedulerconfig.StorageTypeMongo, mongofactory.Builder(db)).
//	    Build(ctx)
//	if err != nil { ... }
//
// # Control without a scheduler
//
// [SchedulerBuilder.BuildStores] builds the task and history stores of a configuration without creating a scheduler;
// [SchedulerBuilder.BuildWith] builds the scheduler over given [Stores] and [NewController] builds a go-horai
// [control.Controller] over them. [Stores.History] is the historyStorage store, or the task store when that section is
// absent. A process that runs the scheduler and manages tasks builds the stores once and shares them:
//
//	stores, err := builder.BuildStores(ctx)
//	if err != nil { ... }
//	sched, err := builder.BuildWith(ctx, stores)
//	controller, err := factory.NewController(stores, logger)
//
// A separate API process builds only the controller with [SchedulerBuilder.BuildController]; the worker process builds
// the scheduler with [SchedulerBuilder.Build] from the same configuration, so both address the same tables and
// history backend. The in-process memory storage cannot be shared between processes, so BuildController fails for it
// with an error matching [corefactory.ErrUnsupported]. No stores are returned on error.
//
// The task store must implement horai.ControlStore (the sqldb storage does); otherwise the error matches
// [corefactory.ErrUnsupported]. When the SQL storage sets ensureSchema, the API and worker processes may both create
// the schema: it is idempotent and safe to run concurrently.
//
// [SchedulerBuilder.UseStorage] accepts custom backend names. For standalone schema
// validation, pass [SchedulerBuilder.RegisteredStorageTypes] results to SetRegisteredTypes.
package factory
