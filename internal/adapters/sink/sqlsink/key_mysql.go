package sqlsink

import (
	"context"
	"database/sql"
	"fmt"
)

const (
	mysqlDuplicateKeyName = "1061"
	mysqlDuplicateEntry   = "1062"
)

// uniqueKey is the key of MySQL.
type uniqueKey struct{}

func (uniqueKey) declare(_ quoter, _ tableDef, defs []string) []string { return defs }

func (uniqueKey) upsert(q quoter, t tableDef) string {
	return " ON DUPLICATE KEY UPDATE " +
		q.assignments(t.valueColumnNames(), func(quoted string) string { return "VALUES(" + quoted + ")" })
}

func (uniqueKey) add(
	ctx context.Context, db *sql.DB, t tableDef, q quoter, errorCode func(error) string,
) error {
	addKey := func(table string) string {
		return fmt.Sprintf("ALTER TABLE %s ADD UNIQUE KEY %s (%s)", table, t.keyName(), q.list(t.key()))
	}
	keyed, unkeyed := t.name+"_keyed", t.name+"_unkeyed"
	dropUnkeyed := "DROP TABLE IF EXISTS " + unkeyed

	_, err := db.ExecContext(ctx, addKey(t.name))
	switch code := errorCode(err); {
	case err == nil:
		return nil
	case code == mysqlDuplicateKeyName:
		// An earlier run may have stopped right after it swapped the tables.
		return execAll(ctx, db, dropUnkeyed)
	case code != mysqlDuplicateEntry:
		return fmt.Errorf("add unique key: %w", err)
	}

	// MySQL cannot tell identical rows apart, so a keyed copy takes the place of
	// the table. Until the swap the table is untouched, and after it the table
	// has the key.
	return execAll(
		ctx, db,
		"DROP TABLE IF EXISTS "+keyed,
		"CREATE TABLE "+keyed+" LIKE "+t.name,
		addKey(keyed),
		//nolint:unqueryvet // a copy must include columns that users added
		fmt.Sprintf("REPLACE INTO %s SELECT * FROM %s", keyed, t.name),
		fmt.Sprintf("RENAME TABLE %[1]s TO %[2]s, %[3]s TO %[1]s", t.name, unkeyed, keyed),
		dropUnkeyed,
	)
}
