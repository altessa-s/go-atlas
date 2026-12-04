// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

// Package postgres opens bounded database/sql pools over pgx and carries application
// transactions through context. [Querier] routes each call through its transaction
// or named pool.
// [NewCommitter] adapts [WithTransaction] for eventbus units of work. [Transaction] detects foreign write transactions. [Committer.Detect]
// identifies the selected pool's open write transaction. [WithTxIsolation] sets the
// committer's default for write transactions it starts. [WithTxRetries] enables whole-body
// replay for replay-safe roots after serialization failures or deadlocks.
// [WithTxRetryLockTimeout] also permits replay after [LockTimeout] when retries
// are enabled. Each attempt may wait for the full lock timeout again.
// Use [WithTxTimeout] or a context deadline to bound the total time.
// Cross-pool nesting and independent commits in replayable
// bodies are rejected. Transaction completion belongs to the owner.
// Prepare [Pools.Binding] during construction to reuse group transactions without
// acquiring another connection at statement time.
// [Open] accepts observability dependencies through functional options.
//
// # Storage errors
//
// [Diagnostic] keeps PostgreSQL errors behind the storage boundary.
// Use errors.Is with an [ErrorKind] to check a diagnostic and [Classify]
// to retrieve the kind and constraint name.
//
//	return postgres.Diagnostic("insert widget", err)
package postgres
