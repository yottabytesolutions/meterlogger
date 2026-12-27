package sqlsink

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/schemastore"
)

// addKeyMigration puts the key on existing tables. Of the rows with the same
// key, one remains.
func addKeyMigration(db *DB, version int, tables ...tableDef) schemastore.Migration {
	return schemastore.Migration{
		Version:     version,
		Description: "identify rows by time and device",
		Up: func(ctx context.Context) error {
			if db.dialect.addKey == nil {
				return nil
			}
			for _, t := range tables {
				if err := db.dialect.addKey(ctx, db.dialect, db.db, t); err != nil {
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

func postgresOnConflict(d Dialect, t tableDef) string {
	return " ON CONFLICT (" + d.eachColumn(t.key(), "%", ", ") + ") DO UPDATE SET " +
		d.eachColumn(t.columnNames(), "% = EXCLUDED.%", ", ")
}

func postgresAddKey(ctx context.Context, d Dialect, db *sql.DB, t tableDef) error {
	createIndex := fmt.Sprintf("CREATE UNIQUE INDEX ON %s (%s)", t.name, d.eachColumn(t.key(), "%", ", "))
	if _, err := db.ExecContext(ctx, createIndex); err == nil {
		return nil
	}

	// There are duplicate rows.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err = execAll(
		ctx, tx,
		// A ctid is unique within one table, and a hypertable consists of many.
		fmt.Sprintf(`DELETE FROM %[1]s older USING %[1]s newer
WHERE %[2]s AND older.tableoid = newer.tableoid AND older.ctid < newer.ctid`,
			t.name, d.eachColumn(t.key(), "older.% = newer.%", " AND ")),
		createIndex,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func mysqlOnConflict(d Dialect, t tableDef) string {
	return " ON DUPLICATE KEY UPDATE " + d.eachColumn(t.columnNames(), "% = VALUES(%)", ", ")
}

func mysqlAddKey(ctx context.Context, d Dialect, db *sql.DB, t tableDef) error {
	addKey := func(table string) string {
		return fmt.Sprintf("ALTER TABLE %s ADD UNIQUE KEY (%s)", table, d.eachColumn(t.key(), "%", ", "))
	}
	if _, err := db.ExecContext(ctx, addKey(t.name)); err == nil {
		return nil
	}

	// There are duplicate rows, and MySQL cannot tell identical rows apart. Fill a
	// keyed copy and swap it with the table. This can start over after any step.
	keyed, old := t.name+"_keyed", t.name+"_unkeyed"
	return execAll(
		ctx, db,
		"DROP TABLE IF EXISTS "+keyed+", "+old,
		"CREATE TABLE "+keyed+" LIKE "+t.name,
		addKey(keyed),
		//nolint:unqueryvet // a copy must include columns that users added
		fmt.Sprintf("REPLACE INTO %s SELECT * FROM %s", keyed, t.name),
		fmt.Sprintf("RENAME TABLE %[1]s TO %[2]s, %[3]s TO %[1]s", t.name, old, keyed),
		"DROP TABLE "+old,
	)
}

// eachColumn puts the quoted name of each column in place of % in format.
func (d Dialect) eachColumn(names []string, format, separator string) string {
	list := make([]string, len(names))
	for i, name := range names {
		list[i] = strings.ReplaceAll(format, "%", d.quoteIdent(name))
	}
	return strings.Join(list, separator)
}
