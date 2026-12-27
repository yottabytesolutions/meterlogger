package qdb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

// TableKey names the symbol that identifies a row of a table together with its
// timestamp.
type TableKey struct {
	Table  string
	Symbol string
}

func HeatKeys(table string) []TableKey { return []TableKey{{table, "serial"}} }

func GridKeys(table string) []TableKey { return []TableKey{{table, "Serienummer"}} }

// SubdeviceKeys covers the gas, water and thermal meters behind a grid meter.
func SubdeviceKeys(table string) []TableKey { return []TableKey{{table, "serial_no"}} }

func SolarKeys(table string) []TableKey {
	return []TableKey{{table, "EnvoySerialNumber"}, {table + "_inverters", "InverterSerialNumber"}}
}

func DucoKeys(table string) []TableKey {
	const node = "node"
	return []TableKey{
		{table + "_box_general", "rfHomeId"},
		{table + "_node", node},
		{table + "_box_node", node},
		{table + "_valve", node},
	}
}

// ReplaceRowsByKey makes a new row replace the one with the same timestamp and
// key. It creates the tables that do not exist; ILP adds the other columns.
// Writing works without this, but then a repeated reading adds a row, so a
// failure is a warning. Without an answer from QuestDB the other tables are not
// tried.
func ReplaceRowsByKey(ctx context.Context, cfg Config, keys []TableKey, logger *slog.Logger) {
	api := newSQLAPI(cfg, logger)
	for _, key := range keys {
		err := api.replaceRowsByKey(ctx, key)
		if errors.Is(err, errNoAnswer) {
			logger.WarnContext(ctx, "questdb: cannot prevent duplicate rows in any table", slog.Any("error", err))
			return
		}
		if err != nil {
			logger.WarnContext(ctx, "questdb: cannot prevent duplicate rows",
				slog.String("table", key.Table), slog.Any("error", err))
		}
	}
}

func (a *sqlAPI) replaceRowsByKey(ctx context.Context, key TableKey) error {
	for _, statement := range []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS "%s" (timestamp TIMESTAMP, %s SYMBOL)
			TIMESTAMP(timestamp) PARTITION BY DAY WAL`, key.Table, key.Symbol),
		fmt.Sprintf(`ALTER TABLE "%s" DEDUP ENABLE UPSERT KEYS(timestamp, %s)`, key.Table, key.Symbol),
	} {
		if _, err := a.query(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
