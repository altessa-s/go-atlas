# postgresconfig

PostgreSQL connection and startup settings for the [pool builder](../../factory/store/postgres). Use `Default()` for programmatic construction
or load the YAML schema with go-nomos. Supply the primary DSN as a redacted secret.

```yaml
postgres:
  dsn: ${POSTGRES_DSN}
  pooling: transaction
  maxOpenConnections: 16
  maxIdleConnections: 8
  pools:
    worker:
      dsn: ${WORKER_DSN}
      maxOpenConnections: 3
      lockTimeout: 6s
```

| Field | Default | Meaning |
| --- | --- | --- |
| dsn | required | PostgreSQL URI or libpq keyword/value string |
| tls | absent | Shared TLS client settings, inherited by named pools unless they supply their own block |
| pooling | direct | direct or transaction |
| maxOpenConnections / maxIdleConnections | 64 / 64 | Primary pool limits |
| connectionMaxLifetime / connectionMaxIdleTime | 30m / 5m | Connection recycling |
| connectTimeout | 5s | Connection establishment |
| statementTimeout / lockTimeout / idleTransactionTimeout | 10s / 3s / 30s | Server limits |
| migrationTimeout | 30s | Total budget for a supplied startup migration hook (minimum 1ms). An earlier caller deadline wins |
| listingTimeout / countBudget | 3s / 50ms | Query-layer budgets. Zero count budget disables exact-count probing |
| pools | empty | Additional named connection reservations |

An empty `tls: {}` requires a trusted certificate for each target hostname. Set `tls.caCerts` for a private CA or `tls.serverName` to pin the
expected name across hosts. A pool's `tls` block replaces the whole primary block. The effective DSN must omit `sslmode` or select `require`,
`verify-ca` or `verify-full`. Invalid certificate settings and DSNs incompatible with an explicit TLS block return errors matching
`coreerrs.ErrInvalidArgument`. Without a TLS block or injected config, pgx follows the DSN and environment. Its default `sslmode=prefer` tries
unverified TLS and permits a plaintext retry.

When the hook runs goose migrations, `WithLockTimeout` bounds lock acquisition within the hook's overall budget.

`Migrations` configures migrations run over their own direct session, for example by a separate command while the application pools
use a transaction pooler:

```yaml
migrations:
  dsn: ${MIGRATIONS_DSN}
  lockTimeout: 5s
```

| Field | Default | Meaning |
| --- | --- | --- |
| dsn | not set | Direct PostgreSQL URI or libpq keyword/value string; required only to migrate |
| lockTimeout | Smaller of 5s and the primary `migrationTimeout` | Longest wait for each lock inside a migration. Zero selects the default. An explicit positive value must fit within `migrationTimeout` |

`Migrations.Validate()` checks the optional DSN and the range of an explicit lock timeout. Use `m.ValidateWith(primary)` to also check
compatibility with the inherited TLS settings and the primary migration budget. `primary.MigrationSession(m)` derives a direct pool with one
connection, no named pools, and statement and lock timeouts set to `migrationTimeout` up to PostgreSQL's limit.

After registering migrations, use the migration session with the pool factory and the separate
[PostgreSQL migrations module](../../store/postgres/migrations). Here `pgfactory` is `factory/store/postgres` and `migrations` is
`store/postgres/migrations`.

```go
func migrate(ctx context.Context, primary postgresconfig.Config, m postgresconfig.Migrations) error {
	if err := m.ValidateWith(primary); err != nil {
		return err
	}
	session := primary.MigrationSession(m)
	pools, err := pgfactory.New(&session).
		UseMigrator(func(ctx context.Context, db *sql.DB) error {
			return migrations.Run(ctx, db,
				migrations.WithLockTimeout(primary.MigrationTimeout),
				migrations.WithMigrationLockTimeout(m.EffectiveLockTimeout(primary)))
		}).
		Build(ctx)
	if err != nil {
		return err
	}
	return pools.Close()
}
```

`UseMigrator` gives the run the primary migration budget, subject to any earlier caller deadline. `WithLockTimeout` sets the runner's checkout
and advisory-lock budget, which otherwise defaults to 30 seconds. `WithMigrationLockTimeout` sets PostgreSQL's lock timeout within each
migration transaction. If you build the pool first and call `migrations.Run` directly, pass the same options and a context bounded with
`context.WithTimeout(ctx, primary.MigrationTimeout)`.

Each named pool requires a positive open limit. Its idle limit defaults to the smaller of this limit and the primary idle limit. An explicit zero
disables retained idle connections. The DSN, pooling mode, statement and lock timeouts inherit from the primary configuration unless overridden.
Total application capacity is the sum of all pool limits, multiplied by the number of replicas.
