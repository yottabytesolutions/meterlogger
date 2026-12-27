//go:build integration

package integration

import (
	"testing"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/clickhouse"
)

// TestClickHouseSink is the flow of testSQLSink against a ClickHouse server,
// which receives the buffered rows on Flush and Close.
func TestClickHouseSink(t *testing.T) {
	p := paramsFromEnv(t, "CLICKHOUSE", 9000, "default", "")
	for _, round := range migrationRounds() {
		t.Run(round, func(t *testing.T) {
			db, err := clickhouse.New(t.Context(), clickHouseConfig(p), testLogger())
			if err != nil {
				t.Fatalf("clickhouse.New: %v", err)
			}
			defer closeDB(t, db)
			storeFlushClose(t.Context(), t, sinkStores{
				heat:    newStore(t, clickhouse.NewHeatStore, db, "heat"),
				grid:    newStore(t, clickhouse.NewGridStore, db, "grid"),
				gas:     newStore(t, clickhouse.NewGasStore, db, "gas"),
				water:   newStore(t, clickhouse.NewWaterStore, db, "water"),
				thermal: newStore(t, clickhouse.NewThermalStore, db, "thermal"),
				solar:   newStore(t, clickhouse.NewSolarStore, db, "solar"),
				duco:    newStore(t, clickhouse.NewDucoStore, db, "duco"),
			})
		})
	}
	verifyOneRowPerTable(t, openRaw(t, "clickhouse", clickHouseDSN(p)), " FINAL")
}

func clickHouseConfig(p dbParams) clickhouse.Config {
	return clickhouse.Config{
		Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Database: p.Database,
	}
}
