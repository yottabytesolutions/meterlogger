//go:build integration

package integration

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/sqlsink"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/tdengine"
	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

func openTDEngine(t *testing.T) (*tdengine.DB, *sql.DB) {
	t.Helper()
	p := paramsFromEnv(t, "TDENGINE", 6041, "root", "taosdata")
	db, err := tdengine.New(t.Context(), tdengine.Config{
		Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Database: p.Database,
	}, testLogger())
	if err != nil {
		t.Fatalf("tdengine.New: %v", err)
	}
	t.Cleanup(func() { closeDB(t, db) })
	raw, err := sql.Open(
		sqlsink.TDEngineDriver, fmt.Sprintf("%s:%s@http(%s:%d)/%s", p.User, p.Password, p.Host, p.Port, p.Database),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeDB(t, raw) })
	return db, raw
}

// TestTDEngineSink is the PostgreSQL flow against a TDEngine server.
func TestTDEngineSink(t *testing.T) {
	db, _ := openTDEngine(t)
	ctors := sqlSinkCtors{
		heat:  tdengine.NewHeatStore,
		grid:  tdengine.NewGridStore,
		solar: tdengine.NewSolarStore,
		duco:  tdengine.NewDucoStore,
	}
	for _, round := range migrationRounds() {
		t.Run(round, func(t *testing.T) {
			storeFlushClose(t.Context(), t, newSQLStores(t.Context(), t, db, ctors))
		})
	}
}

// TestTDEngineDeviceKey stores reports of two inverters and two gas meters with
// the same timestamp, and stores all of them again.
func TestTDEngineDeviceKey(t *testing.T) {
	db, raw := openTDEngine(t)
	ctx := t.Context()
	table := fmt.Sprintf("keyed_%d", time.Now().UnixNano())
	solar, err := tdengine.NewSolarStore(ctx, db, table, testLogger())
	if err != nil {
		t.Fatalf("NewSolarStore: %v", err)
	}
	gas, err := sqlsink.NewGasStore(ctx, db, table+"_gas", testLogger())
	if err != nil {
		t.Fatalf("NewGasStore: %v", err)
	}
	const phase = `it's \ 1?`
	for _, value := range []int{100, 200} {
		data := solarData()
		data.Inverters = append(data.Inverters, data.Inverters[0])
		data.Inverters[1].SerialNumber = "inv2"
		for i := range data.Inverters {
			data.Inverters[i].Phase = phase
			data.Inverters[i].LastReportedWatts = value
		}
		if err = solar.StoreSolarData(ctx, data); err != nil {
			t.Fatalf("StoreSolarData: %v", err)
		}
		for _, serial := range []string{"gas1", "gas2"} {
			reading := domain.GasReading{SerialNo: serial, CapturedAt: data.ReadingTime, ReadingM3: float64(value)}
			if err = gas.StoreGasReading(ctx, reading); err != nil {
				t.Fatalf("StoreGasReading: %v", err)
			}
		}
	}

	for query, args := range map[string][]any{
		"SELECT COUNT(*), SUM(watts) FROM " + table + "_inverters WHERE phase = ?": {phase},
		"SELECT COUNT(*), SUM(reading_m3) FROM " + table + "_gas":                  nil,
	} {
		var rows int
		var sum float64
		if err = raw.QueryRowContext(ctx, query, args...).Scan(&rows, &sum); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if rows != 2 || sum != 400 {
			t.Errorf("%s: got %d rows with sum %v, want 2 rows with sum 400", query, rows, sum)
		}
	}
}
