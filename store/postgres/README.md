# postgres

```go
import "github.com/altessa-s/go-atlas/store/postgres"
```

PostgreSQL connection pools and transactions over pgx and `database/sql`.

## Opening a pool

```go
db, err := postgres.Open(ctx, dsn,
    postgres.WithPooling(postgres.PoolingTransaction),
    postgres.WithMaxOpenConnections(16),
    postgres.WithMaxIdleConnections(8),
    postgres.WithMeter(meter),
    postgres.WithTracer(tracer),
    postgres.WithLogger(logger),
)
if err != nil {
    return err
}
defer db.Close()
```

`dsn` is a `redacted.RedactedString`. The returned `*sql.DB` owns the connections and the pool metric observer. Use `Checker(db)` for health checks.
The configuration factory opens several named pools, each with its own connection reservation and optional DSN. The primary pool is `DefaultPool`.
`WithQueryTracer(tracer)` attaches a pgx tracer, such as a statement log, beside the spans of `WithTracer`. Unlike the spans it sees bound arguments, so keep
it away from logs when they hold private data.
Pass a reserved pool to a repository directly or use `WithPool(ctx, primary, reserved)` to route one operation to a pool for the same database.
Use `Pools.CloseContext(ctx)` to bound the wait for all pools to close. Outstanding closes continue in the background after the context ends.

`WithTLSConfig(*tls.Config)` requires TLS in both pooling modes. Each host and port keeps its place in failover order and receives a clone.
An empty `ServerName` defaults to that host. Plaintext retries are removed. A config with `InsecureSkipVerify` requires the explicit
`WithAllowInsecureSkipVerify()` opt-in. Without a TLS option, pgx honors its DSN and environment settings. The default `sslmode=prefer`
tries unverified TLS and permits plaintext fallback.

| Setting | Default | Effect |
| --- | --- | --- |
| Pooling | direct | Session lifetime or transaction lifetime |
| Max open / idle connections | 64 / 64 | Per-pool limits. Zero idle closes connections on return |
| Connection max lifetime / idle time | 30m / 5m | Connection recycling |
| Connect timeout | 5s | Connection establishment |
| Statement / lock / idle transaction timeouts | 10s / 3s / 30s | PostgreSQL execution limits |
| Pool name | foreground | Fixed label in pool metrics |

In direct mode the connector sets timeout defaults at startup. In both modes an explicit transaction receives its limits with `BEGIN` and
`SET LOCAL` in a single round trip. `WithTransactionSettings` can override the statement, lock and idle-in-transaction timeouts, force a custom
plan, or set `synchronous_commit`. `BeginAsyncCommit` opens an independent transaction with asynchronous WAL flush. A server crash can lose a
recently acknowledged asynchronous commit.

For transaction pooling, configure PgBouncer to track protocol-level prepared statements (`max_prepared_statements > 0`). Give the database role
positive `statement_timeout`, `lock_timeout` and `idle_in_transaction_session_timeout` defaults for autocommit work. `Open` checks these settings
before returning the pool. The connector retires a pooled connection following a failed prepare. The default execution mode uses pgx’s statement cache.
Set `default_query_exec_mode=exec` in the DSN to use the extended protocol without caching. Application SQL should use transaction-local settings and
transaction-scoped locks.

## Application transactions

```go
q := postgres.Querier(db)
return postgres.WithTransaction(ctx, db, func(ctx context.Context) error {
    if _, err := q.ExecContext(ctx, "INSERT INTO items (id) VALUES ($1)", id); err != nil {
        return err
    }
    return events.Save(ctx, event)
})
```

Use `UseSQLDB` for distributed locks. For stores that enlist, call `db, resolve, err := pools.Binding(ctx, name)` during construction.
Check the error, then pass `UseSQLPool(db, resolve)` to the subsystem factory. Only outbox saves enlist. Outbox dispatch runs in store-owned
transactions. Standalone operations use the named pool. Inside a transaction, the resolver compares the identities prepared during binding and
returns `ErrDatabaseMismatch` if they differ. When either pool cannot read `pg_control_system()`, the comparison uses only `current_database()`.
Equal names can then match across clusters, so configure one group per logical database. `Pools.Verify(ctx)` checks the entire group at startup.
When constructing a store directly for the same connection pool, pass `WithTxResolver(postgres.Tx)`. With a plain `UseSQLDB` injection, attach the transaction to each outbox save with the outbox SQL store’s `WithTx` helper. A transaction
belongs to one call. Its owner commits on success and rolls back on error or panic. Nested `WithTransaction` and `WithSnapshot` join the outer
transaction and inherit its isolation and access mode. A top-level snapshot uses read-only repeatable read. Use `WithSavepoint` to roll back a nested
operation while continuing the outer transaction. A savepoint covers the entire transaction. Keep other goroutines off that transaction until the
savepoint handler returns.
A `uow.Runner` also discards hooks and effects registered through a rolled-back savepoint context. Registrations in released savepoints run in their original order after the outer transaction commits.

### Advisory locks

```go
return postgres.WithTransaction(ctx, db, func(txCtx context.Context) error {
    if err := postgres.AdvisoryLock(txCtx, key); err != nil {
        return err
    }
    return repo.Save(txCtx, item)
})
```

`AdvisoryLock` takes an exclusive lock with `pg_advisory_xact_lock`. `AdvisoryLockShared` takes a shared lock with
`pg_advisory_xact_lock_shared`. Both use the same key space. Transactions can hold shared locks on the same key concurrently.
An exclusive lock conflicts with both modes. A request for a conflicting lock waits subject to context cancellation and
PostgreSQL timeouts.

Both functions return `ErrWriteTransactionRequired` before issuing SQL if the context lacks an open writable transaction.
PostgreSQL releases the locks on commit or rollback. Rolling back to a savepoint also releases locks acquired since that
savepoint.

`AdvisoryLockKey` defines the stable mapping from strings to PostgreSQL `bigint` keys. It hashes the bytes of
`go-atlas/postgres:` followed by the unchanged key bytes with FNV-1a 64-bit, then interprets the hash as a signed `int64`.
The namespace and hash are fixed across releases so different versions coordinate on the same key. Use a common key
for operations that must serialize and distinct application prefixes for unrelated resources.

### Units of work

```go
committer, err := postgres.NewCommitter(db)
if err != nil {
    return err
}
runner := uow.New(committer, logger)
return runner.RunWith(ctx, func(txCtx context.Context) error {
    return repo.Save(txCtx, item)
}, uow.WithIsolation(sql.LevelRepeatableRead))
```

By default the runner uses `committer.DetectTransaction` to recognize open transactions across pools, including joins, savepoints and read-only snapshots.
A root `Run` refuses those contexts with `uow.ErrForeignTransaction`. Use `committer.Detect` to inspect write transactions on its selected pool.
The transaction owner alone may call `Commit` or `Rollback`. After completion, cancellation of the owner context, or the end of a savepoint handler,
`Tx` returns the attached handle and `false`. Use the handle only when it is open. SQL store resolvers and executors treat a retained scope as a closed
binding. Statements and nested transactions through these helpers fail with `sql.ErrTxDone`.

Use `WithTxIsolation(sql.LevelRepeatableRead)` in `NewCommitter` to set the default isolation for write transactions it starts. An explicit
`uow.WithIsolation(level)` on a root `Runner.RunWith` overrides that default. With neither configured, PostgreSQL uses its server default.

The default executes the body once. For a replay-safe body, `WithTxRetries(n)` permits up to n additional attempts after SQLSTATE 40001 or 40P01.
`WithTxRetryDelay` sets the initial positive backoff. Each exponential delay is capped at 2 seconds, then randomly shortened by up to 20%.
`WithTxTimeout` caps the root transaction including backoff and retries. Each attempt gets fresh registrations. A replay-enabled committer
rejects a join with `ErrUnsafeReplay`; `BeginAsyncCommit` returns the same error inside its body. Cross-pool
nesting returns `ErrDatabaseMismatch`. Use the supplied context and enlisted repositories throughout a replayable body. Independent writes through a
raw pool, detached roots and external effects are the caller's responsibility.

`WithTxRetryLockTimeout()` also permits replay after `LockTimeout` when `WithTxRetries(n)` is positive. It is disabled by default. Each attempt may
wait for the full lock timeout again, so replay can exceed the caller's per-attempt lock-wait budget. Use `WithTxTimeout` or a context deadline to
bound total time, including backoff.

A server-rejected commit discards registrations and preserves the database error for inspection. An ambiguous commit yields `uow.ErrUnknownOutcome`. A
joined panic poisons the root even if the caller recovers. Use a savepoint to recover from a statement error before continuing the transaction.

An observer panic after a successful commit through the runner returns `ErrPostCommitObserverPanicked` after the unit's effects and hooks are processed.
That commit is final. Standalone `WithTransaction` and `Committer.WithTransaction` propagate observer panics after all observers and notifications run.

Register a callback with `AfterCommit`, or use `AfterCommitContext` to retain request values with a fresh cancellation and transaction scope. The
callback can start a new unit of work. Outside a PostgreSQL transaction these callbacks run immediately. `NotifyAfterCommit` coalesces notifications
to a channel across a transaction. Finish all operations and hook registrations before returning from the handler. A retained closed scope discards
new hook and notification registrations.

On pools opened with `Open` or `NewConnector`, `Querier` retries a standalone statement once if the driver establishes that it sent no data. The
subsystem SQL stores apply the same limit through their `database/sql` connection leases. A transaction stays on its own connection, and an iteration
or scan error is final. Use an executor with contexts for the same logical database. Call `CheckDatabase(ctx, db)` at a boundary that accepts a
transaction context and a separately supplied pool. Call `CheckDirect(ctx, conn, database)` before session-level work to verify backend identity and
reject a transaction pooler with `ErrDirectConnectionRequired`. Code using `*sql.DB` directly receives Go's native bad-connection retry policy.

Use `Diagnostic(op, err)` when returning statement errors across a storage boundary. It discards the driver error and formats only the operation,
Go error type and validated SQLSTATE. The returned error supports `SQLState() string` and matches the following targets with `errors.Is`.

| Failure                           | PostgreSQL targets                        | Core error class        |
|-----------------------------------|-------------------------------------------|-------------------------|
| Unique constraint violation       | `Unique`                                  | `ErrAlreadyExists`      |
| Foreign key or check violation    | `ForeignKey`, `Check`                     | `ErrFailedPrecondition` |
| Serialization failure or deadlock | `Serialization`, `Deadlock`               |                         |
| Query or context cancellation     | `Canceled`                               |                         |
| Server statement timeout          | `StatementTimeout`, `Timeout`             |                         |
| Client context deadline           | `Timeout`                                |                         |
| Connection failure                | `ConnectionBeforeSend`, `ConnectionLost`  | `ErrUnavailable`        |
| Lock acquisition failure (55P03)  | `LockTimeout`                             |                         |
| Closed connection pool            | `PoolClosed`                              |                         |
| Network timeout                   | `Timeout` and the connection failure kind | `ErrUnavailable`        |

Diagnostics also preserve existing matches to core error classes, `context.Canceled`, `context.DeadlineExceeded`, `sql.ErrNoRows`,
`sql.ErrConnDone`, `sql.ErrTxDone`, and `driver.ErrBadConn`. A server statement timeout matches `Timeout` without implying a client deadline.
Server certificate verification failures match `ErrTLSCertificateVerification`.

`Classify` and `ClassifyContext` work with both driver errors and diagnostics, including constraint names for integrity violations.
`UniqueViolation` returns the constraint name, `IsUniqueViolation` tests for the violation, and `IsRetryable` identifies failures eligible for
whole-transaction replay. An ambiguous connection failure can represent a committed write. PostgreSQL reports server-side timeout and cancellation as
SQLSTATE 57014. `ClassifyContext(ctx, err)` classifies this code as `Timeout` for a deadline, `Canceled` for cancellation, and `StatementTimeout` for
an active or nil context. `Classify(err)` uses English server messages for 57014 and returns `Unknown` for unrecognized text. A diagnostic with
unrecognized 57014 text matches `Canceled` for callers checking the SQLSTATE class.

A lock acquisition failure under `lock_timeout` or `NOWAIT` (SQLSTATE 55P03) is `LockTimeout`. An explicit transaction enters a failed state.
Inside `WithSavepoint`, a successful rollback to the savepoint lets the outer transaction continue.
`RetryableTransaction()` and `IsRetryable` return false for `LockTimeout`. The committer retries it only with `WithTxRetryLockTimeout()`.
Startup failures reported as a pgx
connection error are `ConnectionBeforeSend`. For example, PostgreSQL can refuse a new session with SQLSTATE 53300 (`too_many_connections`).
A statement on a closed `*sql.DB` is `PoolClosed`.

## Migrations

Register Go migrations in the [migrations module](migrations) and call `migrations.Run(ctx, db)` on a direct pool. Goose records each version in the
same transaction as its changes. Use `migrations.Status` to inspect the ledger and `migrations.Down` to revert the most recent version.

## Migrating an application

1. Replace the local PostgreSQL configuration with `config/postgres.Config`. Move each reservation into `pools` and carry over its size, lock timeout
   and optional DSN. Listing and count budgets remain available to the application's query layer.
2. Open pools with `factory/store/postgres.New(&cfg).Build(ctx)`. Supply the migration callback with `UseMigrator` for startup migrations on the
   direct primary pool. Inject the logger, meter, tracer and health registrar on the builder. Close the returned pools at shutdown.
3. Replace the local transaction, savepoint, snapshot, commit-hook and settings helpers with their same-named functions here. Pass
   `postgres.Querier(db)` to repositories constructed once, or `postgres.Queryer(ctx, db)` when constructing a query object per call. For example, a
   client that uses sqlc with `database/sql` can call `queries := generated.New(postgres.Querier(db))`.
4. Prepare `pools.Binding(ctx, name)` and pass its pool and resolver to `UseSQLPool`, or inject `WithTxResolver(postgres.Tx)` directly. Remove per-call outbox
   transaction attachment. Use `Classify` or `UniqueViolation` to map constraints to application errors. Column encryption, domain error policy and
   listing logic stay with the application.

Pool metrics are listed in the [metrics reference](../../docs/metrics.md#postgres). Client spans require a sampled, recording parent. They contain the
statement name or operation, normalized SQL text (up to 2 KiB), database and server attributes, affected rows and SQLSTATE. Bind parameter values and
server error messages are omitted. Use placeholders for sensitive values because literals written into SQL are part of its text.
