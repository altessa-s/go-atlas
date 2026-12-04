// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package sqldb

import (
	"context"
	"database/sql"
	"strings"

	"github.com/altessa-s/go-atlas/internal/sqldialect"
	"github.com/altessa-s/go-atlas/reliability/outbox"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

// The predecessor query and its partial index use the same fixed predicate so
// PostgreSQL can match the index even with a generic prepared plan.
const undeliveredStatuses = "('" + string(outbox.StatusPending) + "', '" +
	string(outbox.StatusInProgress) + "', '" + string(outbox.StatusFailed) + "')"

const orderIndexExpression = "substr(COALESCE(order_key, topic), 1, 255)"

// Match the catalog representation of the migration DDL, independent of the
// index name. The two B-tree keys must sort in the same direction.
const orderIndexPredicate = "((status)::text = ANY ((ARRAY[" +
	"'" + string(outbox.StatusPending) + "'::character varying, " +
	"'" + string(outbox.StatusInProgress) + "'::character varying, " +
	"'" + string(outbox.StatusFailed) + "'::character varying])::text[]))"

const orderIndexQuery = `SELECT EXISTS (
	SELECT 1
	FROM pg_index AS i
	JOIN pg_class AS c ON c.oid = i.indexrelid
	JOIN pg_am AS am ON am.oid = c.relam
	WHERE i.indrelid = to_regclass($1) AND i.indisvalid AND i.indisready AND i.indislive
	  AND am.amname = 'btree' AND i.indnkeyatts = 2 AND i.indoption[0] = i.indoption[1]
	  AND pg_get_indexdef(i.indexrelid, 1, false) = $2
	  AND pg_get_indexdef(i.indexrelid, 2, false) = 'seq'
	  AND pg_get_expr(i.indpred, i.indrelid) = $3
)`

func (s *Store) checkOrderIndex(row *sql.Row) error {
	var valid bool
	if err := row.Scan(&valid); err != nil {
		return sqldialect.SafeError(nil, "check PostgreSQL outbox ordering index", err)
	}
	if !valid {
		return coreerrs.Wrapf(coreerrs.ErrFailedPrecondition,
			"outbox table %s requires a valid PostgreSQL ordering index: apply the ordering index migration or rebuild the invalid index", s.table)
	}
	return nil
}

// indexes are the events table's default secondary indexes: the suffix of each name
// (see [sqldialect.Style.IndexName]) and its columns. Every one leads with
// status, the column every statement of the store filters on.
var indexes = [...]struct{ suffix, columns string }{
	// The claim query, one status at a time, in its ORDER BY order; Stats.
	{"fetch", "status, created_at, seq"},
	// The unlock sweep.
	{"locked", "status, locked_on"},
	// Retention.
	{"published", "status, published_at"},
	// The expiry sweep.
	{"expires", "status, expires_at"},
}

// EnsureSchema creates the events table and its indexes if they do not exist.
// It is idempotent and safe to run concurrently from several
// instances; call it once at startup, or apply the same DDL through your
// migration tool — [New] performs no I/O. On PostgreSQL with [WithKeyOrder],
// it also verifies the ordering index is valid. ctx bounds the operation.
//
// On PostgreSQL the DDL runs in one transaction under an advisory lock on the
// table name, so instances creating the same absent table at once take turns
// instead of colliding in the catalog. MySQL serializes concurrent CREATE
// TABLE IF NOT EXISTS itself; it has no CREATE INDEX IF NOT EXISTS, so the
// indexes are declared inline.
func (s *Store) EnsureSchema(ctx context.Context) error {
	if s.dialect.name == DialectPostgres {
		if err := sqldialect.ExecPostgresDDL(ctx, s.db.DB, []string{s.name}, s.ddl()); err != nil {
			return coreerrs.WrapOperationWithContext(err, "create outbox schema", "table "+s.table)
		}
		if s.keyOrder {
			return s.checkOrderIndex(s.db.DB.QueryRowContext(ctx, orderIndexQuery, s.table, orderIndexExpression, orderIndexPredicate))
		}
		return nil
	}
	for _, stmt := range s.ddl() {
		if _, err := s.db.DB.ExecContext(ctx, stmt); err != nil {
			return coreerrs.WrapOperationWithContext(err, "create outbox schema", "table "+s.table)
		}
	}
	return nil
}

// ddl returns the statements that create the events table and its indexes.
func (s *Store) ddl() []string {
	t, d := s.table, s.dialect
	if d.name == DialectPostgres {
		stmts := make([]string, 0, 1+len(indexes))
		stmts = append(stmts,
			`CREATE TABLE IF NOT EXISTS `+t+` (
  id              VARCHAR(255) COLLATE "C" PRIMARY KEY,
  seq             BIGINT       GENERATED ALWAYS AS IDENTITY,
  topic           BYTEA        NOT NULL,
  order_key       BYTEA        NULL,
  payload         BYTEA        NULL,
  status          VARCHAR(32)  NOT NULL,
  created_at      TIMESTAMPTZ  NOT NULL,
  attempts        BIGINT       NOT NULL DEFAULT 0,
  error           BYTEA        NULL,
  last_attempt_on TIMESTAMPTZ  NULL,
  locked_on       TIMESTAMPTZ  NULL,
  lock_token      VARCHAR(64)  NULL,
  next_attempt_at TIMESTAMPTZ  NULL,
  published_at    TIMESTAMPTZ  NULL,
  expires_at      TIMESTAMPTZ  NULL
)`)
		for _, ix := range indexes {
			stmts = append(stmts, `CREATE INDEX IF NOT EXISTS `+d.IndexName(s.name, ix.suffix)+` ON `+t+` (`+ix.columns+`)`)
		}
		if s.keyOrder {
			stmts = append(stmts, "CREATE INDEX IF NOT EXISTS "+d.IndexName(s.name, "order_key")+
				" ON "+t+" ("+orderIndexExpression+", seq) WHERE status IN "+undeliveredStatuses)
		}
		return stmts
	}
	// topic and error are arbitrary Go strings — a handler error may contain
	// NUL, which PostgreSQL TEXT rejects — so they are stored as bytes.
	//
	// seq records insertion order: Save stamps a whole batch with one
	// CreatedAt, and compaction needs the last-saved event of a key to sort
	// last, so seq — not the random ID — breaks CreatedAt ties.
	//
	// Binary string types compare byte-wise with no padding or case folding and
	// never inherit the database's default character set. MySQL has no CREATE
	// INDEX IF NOT EXISTS, so the indexes are declared inline.
	var inline strings.Builder
	for _, ix := range indexes {
		inline.WriteString(",\n  INDEX " + d.IndexName(s.name, ix.suffix) + " (" + ix.columns + ")")
	}
	if s.keyOrder {
		inline.WriteString(",\n  INDEX " + d.IndexName(s.name, "order_key") + " (order_key(255), status, seq)")
	}
	return []string{
		`CREATE TABLE IF NOT EXISTS ` + t + ` (
  id              VARBINARY(255) NOT NULL PRIMARY KEY,
  seq             BIGINT         NOT NULL AUTO_INCREMENT UNIQUE,
  topic           LONGBLOB       NOT NULL,
  order_key       LONGBLOB       NULL,
  payload         LONGBLOB       NULL,
  status          VARCHAR(32)    NOT NULL,
  created_at      DATETIME(6)    NOT NULL,
  attempts        BIGINT         NOT NULL DEFAULT 0,
  error           LONGBLOB       NULL,
  last_attempt_on DATETIME(6)    NULL,
  locked_on       DATETIME(6)    NULL,
  lock_token      VARBINARY(64)  NULL,
  next_attempt_at DATETIME(6)    NULL,
  published_at    DATETIME(6)    NULL,
  expires_at      DATETIME(6)    NULL` + inline.String() + `
) ENGINE=InnoDB`,
	}
}
