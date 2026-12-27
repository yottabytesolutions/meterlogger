package sqlsink

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/schemastore"
)

// keyModel is how a dialect makes the time and device identify a row.
type keyModel interface {
	// declare puts the key in the column definitions of a new table.
	declare(q quoter, t tableDef, defs []string) []string
	// add puts the key on a table that exists without it. Of the rows with the
	// same key, one remains. It is safe to run again after any failure.
	add(ctx context.Context, db *sql.DB, t tableDef, q quoter, errorCode func(error) string) error
	// upsert completes an INSERT, so that it replaces the row with the same key.
	upsert(q quoter, t tableDef) string
}

func addKeyMigration(db *DB, version int, tables ...tableDef) schemastore.Migration {
	return schemastore.Migration{
		Version:     version,
		Description: "identify rows by time and device",
		Up: func(ctx context.Context) error {
			d := db.dialect
			for _, t := range tables {
				if err := d.keys.add(ctx, db.db, t, d.quote, d.errorCode); err != nil {
					return fmt.Errorf("table %s: %w", t.name, err)
				}
			}
			return nil
		},
	}
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func execAll(ctx context.Context, db execer, statements ...string) error {
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func execInTx(ctx context.Context, db *sql.DB, statements ...string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err = execAll(ctx, tx, statements...); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}
