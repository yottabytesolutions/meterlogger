package sqlsink

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/schemastore"
)

// keyedTable is a table in which key identifies a row. Storing a row again
// replaces it.
type keyedTable struct {
	name    string
	columns []column
	key     []string
}

func (t keyedTable) insertSQL(d Dialect) string {
	insert := insertSQL(d, t.name, t.columns)
	if d.onConflict != nil {
		insert += d.onConflict(d, t)
	}
	return insert
}

// quoted returns the names as a quoted list, each formatted with format.
func quoted(d Dialect, names []string, format string) string {
	list := make([]string, len(names))
	for i, name := range names {
		list[i] = strings.ReplaceAll(format, "%", d.quoteIdent(name))
	}
	return strings.Join(list, ", ")
}

func (t keyedTable) columnNames() []string {
	names := make([]string, len(t.columns))
	for i, c := range t.columns {
		names[i] = c.name
	}
	return names
}

// addKeyMigration puts the key on an existing table. Of the rows with the same
// key, one remains.
func addKeyMigration(d Dialect, db *sql.DB, version int, description string, t keyedTable) schemastore.Migration {
	return schemastore.Migration{
		Version:     version,
		Description: description,
		Up:          func(ctx context.Context) error { return d.addKey(ctx, d, db, t) },
	}
}

func execAll(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, statements ...string,
) error {
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func postgresOnConflict(d Dialect, t keyedTable) string {
	return " ON CONFLICT (" + quoted(d, t.key, "%") + ") DO UPDATE SET " +
		quoted(d, t.columnNames(), "% = EXCLUDED.%")
}

func postgresAddKey(ctx context.Context, d Dialect, db *sql.DB, t keyedTable) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	sameKey := strings.ReplaceAll(quoted(d, t.key, "older.% = newer.%"), ", ", " AND ")
	if err = execAll(
		ctx, tx,
		// A ctid is unique within one table, and a hypertable consists of many.
		fmt.Sprintf(`DELETE FROM %[1]s older USING %[1]s newer
WHERE %[2]s AND older.tableoid = newer.tableoid AND older.ctid < newer.ctid`, t.name, sameKey),
		fmt.Sprintf("CREATE UNIQUE INDEX ON %s (%s)", t.name, quoted(d, t.key, "%")),
	); err != nil {
		return err
	}
	return tx.Commit()
}

func mysqlOnConflict(d Dialect, t keyedTable) string {
	return " ON DUPLICATE KEY UPDATE " + quoted(d, t.columnNames(), "% = VALUES(%)")
}

// mysqlAddKey fills a keyed copy and swaps it with the table, since MySQL
// cannot tell identical rows apart. It can start over after any step.
func mysqlAddKey(ctx context.Context, d Dialect, db *sql.DB, t keyedTable) error {
	keyed, old := t.name+"_keyed", t.name+"_unkeyed"
	return execAll(
		ctx, db,
		"DROP TABLE IF EXISTS "+keyed+", "+old,
		"CREATE TABLE "+keyed+" LIKE "+t.name,
		fmt.Sprintf("ALTER TABLE %s ADD UNIQUE KEY (%s)", keyed, quoted(d, t.key, "%")),
		//nolint:unqueryvet // a copy must include columns that users added
		fmt.Sprintf("REPLACE INTO %s SELECT * FROM %s", keyed, t.name),
		fmt.Sprintf("RENAME TABLE %[1]s TO %[2]s, %[3]s TO %[1]s", t.name, old, keyed),
		"DROP TABLE "+old,
	)
}
