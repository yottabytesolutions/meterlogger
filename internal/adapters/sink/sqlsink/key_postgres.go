package sqlsink

import (
	"context"
	"database/sql"
	"fmt"
)

const postgresUniqueViolation = "23505"

// uniqueIndex is the key of PostgreSQL and TimescaleDB.
type uniqueIndex struct{}

func (uniqueIndex) declare(_ quoter, _ tableDef, defs []string) []string { return defs }

func (uniqueIndex) upsert(q quoter, t tableDef) string {
	return " ON CONFLICT (" + q.list(t.key()) + ") DO UPDATE SET " +
		q.assignments(t.valueColumnNames(), func(quoted string) string { return "EXCLUDED." + quoted })
}

func (uniqueIndex) add(
	ctx context.Context, db *sql.DB, t tableDef, q quoter, errorCode func(error) string,
) error {
	createIndex := fmt.Sprintf(
		"CREATE UNIQUE INDEX IF NOT EXISTS %s ON %s (%s)", t.keyName(), t.name, q.list(t.key()),
	)
	_, err := db.ExecContext(ctx, createIndex)
	if err == nil {
		return nil
	}
	if errorCode(err) != postgresUniqueViolation {
		return fmt.Errorf("create unique index: %w", err)
	}
	// A ctid is unique within one table, and a hypertable consists of many.
	deleteOlder := fmt.Sprintf(
		`DELETE FROM %[1]s older USING %[1]s newer
WHERE %[2]s AND older.tableoid = newer.tableoid AND older.ctid < newer.ctid`,
		t.name, q.sameIn(t.key(), "older", "newer"),
	)
	return execInTx(ctx, db, deleteOlder, createIndex)
}
