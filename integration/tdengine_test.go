//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/sqlsink"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/tdengine"
	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

func tdengineParams(t *testing.T) dbParams {
	t.Helper()
	return paramsFromEnv(t, "TDENGINE", 6041, "root", "taosdata")
}

func openTDEngine(ctx context.Context, p dbParams) (*sqlsink.DB, error) {
	return tdengine.New(ctx, tdengine.Config{
		Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Database: p.Database,
	}, testLogger())
}

func tdengineDSN(p dbParams) string {
	return fmt.Sprintf("%s:%s@http(%s:%d)/%s", p.User, p.Password, p.Host, p.Port, p.Database)
}

func TestTDEngineSink(t *testing.T) {
	p := tdengineParams(t)
	open := func(ctx context.Context) (*sqlsink.DB, error) { return openTDEngine(ctx, p) }
	testSQLSink(t, open, openRaw(t, sqlsink.TDEngineDriver, tdengineDSN(p)))
}

// TestTDEngineDeviceKey stores reports of two inverters and two gas meters with
// the same timestamp, and stores all of them again.
func TestTDEngineDeviceKey(t *testing.T) {
	p := tdengineParams(t)
	ctx := t.Context()
	db, err := openTDEngine(ctx, p)
	if err != nil {
		t.Fatalf("tdengine.New: %v", err)
	}
	defer closeDB(t, db)
	raw := openRaw(t, sqlsink.TDEngineDriver, tdengineDSN(p))
	table := fmt.Sprintf("keyed_%d", time.Now().UnixNano())
	solar := newStore(t, sqlsink.NewSolarStore, db, table)
	gas := newStore(t, sqlsink.NewGasStore, db, table+"_gas")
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
