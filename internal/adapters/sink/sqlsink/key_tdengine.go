package sqlsink

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
)

// compositeKey is the key of TDEngine, which always replaces the row with the
// same time unless a second column is in the primary key from the start.
type compositeKey struct{}

// declare makes the device the second column, which is where TDEngine wants
// the rest of the primary key.
func (compositeKey) declare(q quoter, t tableDef, defs []string) []string {
	i := slices.IndexFunc(t.columns, func(c column) bool { return c.name == t.device })
	device := q.ident(t.device) + " " + tdengineDeviceKeyType(t.columns[i].kind) + " PRIMARY KEY"
	return slices.Insert(slices.Delete(slices.Clone(defs), i, i+1), 1, device)
}

func (compositeKey) add(context.Context, *sql.DB, tableDef, quoter, func(error) string) error {
	return nil
}

func (compositeKey) upsert(quoter, tableDef) string { return "" }

func tdengineDeviceKeyType(k columnKind) string {
	switch k {
	case kindText:
		return "VARCHAR(255)"
	case kindShortText:
		return "VARCHAR(64)"
	case kindInt:
		return typeInt
	case kindTimestamp, kindDouble, kindBigInt, kindBool:
	}
	panic(fmt.Sprintf("column kind %d cannot identify a device", k))
}
