// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package postgresit_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-atlas-core/runtime/concurrency"
	"github.com/altessa-s/go-atlas/store/postgres/migrations"
	"github.com/altessa-s/go-atlas/store/postgres/postgrestest"
)

// The test migrations register in the process-wide registry, as an application's do. Only the tests of this file run them, each on
// its own throwaway database.
const (
	versionCreateProbe int64 = 2026112301
	versionSeedProbe   int64 = 2026112302
)

// Only the run carrying this context value pauses inside the second migration.
type migrationGate struct {
	entered chan time.Time
	resume  chan struct{}
}

func init() {
	migrations.MustRegister(versionCreateProbe, "create probe", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE mig_probe (id int PRIMARY KEY)`)
		return err
	}, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TABLE mig_probe`)
		return err
	})
	migrations.MustRegister(versionSeedProbe, "seed probe", func(ctx context.Context, tx *sql.Tx) error {
		if gate, ok := ctx.Value(migrationGateKey{}).(*migrationGate); ok {
			deadline, _ := ctx.Deadline()
			gate.entered <- deadline
			select {
			case <-gate.resume:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO mig_probe (id) VALUES (1)`)
		return err
	}, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM mig_probe WHERE id = 1`)
		return err
	})
}

type migrationGateKey struct{}

func applied(t testing.TB, db *sql.DB) map[int64]bool {
	t.Helper()
	status, err := migrations.Status(t.Context(), db)
	require.NoError(t, err)
	out := map[int64]bool{}
	for _, s := range status {
		out[s.Version] = s.Applied
	}
	return out
}

func TestMigrations_RunIsIdempotentAndDownReverts(t *testing.T) {
	t.Parallel()
	db := postgrestest.New(t)

	require.Equal(t, map[int64]bool{versionCreateProbe: false, versionSeedProbe: false}, applied(t, db))
	require.NoError(t, migrations.Down(t.Context(), db), "empty ledger")
	require.NoError(t, migrations.Run(t.Context(), db))
	require.NoError(t, migrations.Run(t.Context(), db), "a second run applies nothing")
	require.Equal(t, 1, count(t, t.Context(), db, "mig_probe"))
	require.Equal(t, map[int64]bool{versionCreateProbe: true, versionSeedProbe: true}, applied(t, db))

	status, err := migrations.Status(t.Context(), db)
	require.NoError(t, err)
	require.Equal(t, "seed probe", status[1].Description)
	require.False(t, status[1].AppliedAt.IsZero())

	require.NoError(t, migrations.Down(t.Context(), db))
	require.Zero(t, count(t, t.Context(), db, "mig_probe"))
	require.Equal(t, map[int64]bool{versionCreateProbe: true, versionSeedProbe: false}, applied(t, db))

	require.NoError(t, migrations.Run(t.Context(), db))
	require.Equal(t, 1, count(t, t.Context(), db, "mig_probe"))
}

// Replicas starting together migrate once: the runs serialize on the advisory lock, and the later ones find nothing pending.
// Without the lock the second CREATE TABLE or version insert would fail.
func TestMigrations_ConcurrentRunsMigrateOnce(t *testing.T) {
	t.Parallel()
	db := postgrestest.New(t)

	err := concurrency.Process(t.Context(), []int{0, 1, 2, 3}, func(ctx context.Context, _ int) error {
		return migrations.Run(ctx, db)
	}, concurrency.WithConcurrency[int](4))
	require.NoError(t, err)
	require.Equal(t, 1, count(t, t.Context(), db, "mig_probe"))
	require.Equal(t, map[int64]bool{versionCreateProbe: true, versionSeedProbe: true}, applied(t, db))
}

// Status reads the version table once, so while a run applies the migrations one by one it reports a
// state the run passes through: the applied migrations are always a prefix of the registered ones.
func TestMigrations_StatusIsConsistentDuringARun(t *testing.T) {
	t.Parallel()
	db := postgrestest.New(t)

	gate := &migrationGate{entered: make(chan time.Time, 1), resume: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), migrationGateKey{}, gate), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- migrations.Run(ctx, db, migrations.WithLockTimeout(time.Second)) }()
	select {
	case deadline := <-gate.entered:
		callerDeadline, _ := ctx.Deadline()
		require.Equal(t, callerDeadline, deadline, "migration inherits the caller deadline")
	case err := <-done:
		t.Fatalf("run finished before second migration: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Observe the public Status call on a separate client connected to the same isolated database.
	observer, err := db.Conn(ctx)
	require.NoError(t, err)
	var cfg *pgx.ConnConfig
	require.NoError(t, observer.Raw(func(raw any) error {
		cfg = raw.(interface{ Conn() *pgx.Conn }).Conn().Config()
		return nil
	}))
	require.NoError(t, observer.Close())
	trace := new(migrationTrace)
	cfg.Tracer = trace
	reader := stdlib.OpenDB(*cfg)
	defer func() { _ = reader.Close() }()
	status, err := migrations.Status(ctx, reader)
	require.NoError(t, err)
	require.Len(t, status, 2)
	var reads int
	for _, query := range trace.queries {
		if strings.Contains(query, migrations.DefaultTableName) {
			reads++
		}
	}
	require.Equal(t, 1, reads, "one ledger snapshot")
	require.True(t, status[0].Applied)
	require.False(t, status[1].Applied)
	close(gate.resume)
	require.NoError(t, <-done)
	require.True(t, applied(t, db)[versionSeedProbe])
}

// A run waits for the advisory lock at most lockTimeout, then fails without applying anything.
func TestMigrations_LockTimeout(t *testing.T) {
	t.Parallel()
	db := postgrestest.New(t)
	const lockID int64 = 727274

	holder, err := db.Conn(t.Context())
	require.NoError(t, err)
	defer func() { _ = holder.Close() }()
	_, err = holder.ExecContext(t.Context(), `SELECT pg_advisory_lock($1)`, lockID)
	require.NoError(t, err)

	start := time.Now()
	err = migrations.Run(t.Context(), db, migrations.WithLockID(lockID), migrations.WithLockTimeout(time.Second))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 10*time.Second, "the wait is bounded by the lock timeout")
	require.Equal(t, map[int64]bool{versionCreateProbe: false, versionSeedProbe: false}, applied(t, db))

	// Status reads without the lock, so it answers at once while another session holds it.
	start = time.Now()
	status, err := migrations.Status(t.Context(), db, migrations.WithLockID(lockID), migrations.WithLockTimeout(time.Second))
	require.NoError(t, err)
	require.Len(t, status, 2)
	require.Less(t, time.Since(start), 500*time.Millisecond, "Status does not wait for the lock")

	_, err = holder.ExecContext(t.Context(), `SELECT pg_advisory_unlock($1)`, lockID)
	require.NoError(t, err)
	require.NoError(t, migrations.Run(t.Context(), db, migrations.WithLockID(lockID), migrations.WithLockTimeout(time.Second)))
	require.Equal(t, 1, count(t, t.Context(), db, "mig_probe"))
}

func TestMigrations_StepLockTimeout(t *testing.T) { //nolint:paralleltest // t.Setenv
	// Exercise the fixture's URI normalization whenever the configured endpoint uses a URI.
	dsn := fixtureDSN(t)
	if scheme, rest, ok := strings.Cut(dsn, "://"); ok && (scheme == "postgres" || scheme == "postgresql") {
		t.Setenv(postgrestest.DefaultEnv, strings.ToUpper(scheme)+"://"+rest)
	}
	db := postgrestest.New(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, "CREATE TABLE mig_ddl (id int PRIMARY KEY)")
	require.NoError(t, err)

	fixtureConn, err := db.Conn(ctx)
	require.NoError(t, err)
	var cfg *pgx.ConnConfig
	rawErr := fixtureConn.Raw(func(raw any) error {
		cfg = raw.(interface{ Conn() *pgx.Conn }).Conn().Config()
		return nil
	})
	require.NoError(t, fixtureConn.Close())
	require.NoError(t, rawErr)
	cfg.RuntimeParams["lock_timeout"] = "30000"
	pool := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	pool.SetMaxOpenConns(1)

	const stepLockTimeout = 250 * time.Millisecond
	alterTable := func(ctx context.Context, tx *sql.Tx, query string) error {
		var timeout string
		if err := tx.QueryRowContext(ctx, "SHOW lock_timeout").Scan(&timeout); err != nil {
			return err
		}
		if want := stepLockTimeout.String(); timeout != want {
			return fmt.Errorf("lock_timeout = %q, want %q", timeout, want)
		}
		_, err := tx.ExecContext(ctx, query)
		return err
	}
	var registry migrations.Registry
	require.NoError(t, registry.Register(1, "add column", func(ctx context.Context, tx *sql.Tx) error {
		return alterTable(ctx, tx, "ALTER TABLE mig_ddl ADD COLUMN extra int")
	}, func(ctx context.Context, tx *sql.Tx) error {
		return alterTable(ctx, tx, "ALTER TABLE mig_ddl DROP COLUMN extra")
	}))
	opts := []migrations.Option{
		migrations.WithRegistry(&registry), migrations.WithTableName("mig_ddl_versions"),
		migrations.WithMigrationLockTimeout(stepLockTimeout),
	}
	for _, step := range []struct {
		name string
		run  func(context.Context, *sql.DB, ...migrations.Option) error
	}{{"up", migrations.Run}, {"down", migrations.Down}} {
		t.Run(step.name, func(t *testing.T) { //nolint:paralleltest // down follows the committed up step
			ctx := t.Context()
			holder, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = holder.Rollback() }()
			_, err = holder.ExecContext(ctx, "LOCK TABLE mig_ddl IN ACCESS SHARE MODE")
			require.NoError(t, err)

			deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			err = step.run(deadline, pool, opts...)
			require.ErrorContains(t, err, "SQLSTATE 55P03")
			require.NoError(t, deadline.Err(), "PostgreSQL enforces the step timeout before the caller deadline")

			require.NoError(t, holder.Rollback())
			var lockTimeout string
			require.NoError(t, pool.QueryRowContext(ctx, "SHOW lock_timeout").Scan(&lockTimeout))
			require.Equal(t, "30s", lockTimeout, "the session setting survives rollback")

			require.NoError(t, step.run(ctx, pool, opts...), "retry succeeds after the table lock is released")
			require.NoError(t, pool.QueryRowContext(ctx, "SHOW lock_timeout").Scan(&lockTimeout))
			require.Equal(t, "30s", lockTimeout, "the session setting survives commit")
		})
	}
}

// The trace records statements sent on this client, including an attempted lock that was later released.
type migrationTrace struct{ queries []string }

func (t *migrationTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	t.queries = append(t.queries, d.SQL)
	return ctx
}
func (*migrationTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestMigrations_RejectsPoolerBeforeLock(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("PGBOUNCER_DSN")
	if dsn == "" {
		t.Skip("PGBOUNCER_DSN not configured")
	}
	cfg, err := pgx.ParseConfig(dsn)
	require.True(t, err == nil, "invalid PgBouncer DSN")
	trace := new(migrationTrace)
	cfg.Tracer = trace
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	db := stdlib.OpenDB(*cfg)
	defer func() { _ = db.Close() }()
	require.ErrorIs(t, migrations.Run(t.Context(), db), migrations.ErrDirectConnectionRequired)
	require.Len(t, trace.queries, 1)
	require.Contains(t, strings.ToLower(trace.queries[0]), "pg_backend_pid()")
}
