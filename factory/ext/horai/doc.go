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
// [SchedulerBuilder.BuildStorage] builds the task and history stores of the same configuration without creating a
// scheduler, and [SchedulerBuilder.BuildController] adds a go-horai [control.Controller] over the task store. An API
// process uses them to pause, resume or trigger tasks and to read scheduler status and history, while a worker process
// builds the scheduler with [SchedulerBuilder.Build] from the same configuration and so addresses the same tables and
// history backend:
//
//	controller, stores, err := factory.New(cfg.Scheduler).
//	    UseLogger(logger).
//	    UseSQLDB(db).
//	    BuildController(ctx)
//	if err != nil { ... }
//	task, err := controller.Pause(ctx, "nightly-report", revision)
//
// The task store must implement horai.ControlStore (the memory and sqldb storages do); otherwise
// [SchedulerBuilder.BuildController] fails with an error matching [corefactory.ErrUnsupported]. When the SQL storage
// sets ensureSchema, the API and worker processes may both create the schema: the DDL is idempotent and serialized.
//
// [SchedulerBuilder.UseStorage] accepts custom backend names. For standalone schema
// validation, pass [SchedulerBuilder.RegisteredStorageTypes] results to SetRegisteredTypes.
package factory
