//go:build integration

package integration

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	_ "github.com/taosdata/driver-go/v3/taosRestful" // REST driver for the raw connection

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

// tdengineDriver is the REST driver as it registers itself. It writes text
// parameters without quotes, so the raw connection takes none.
const tdengineDriver = "taosRestful"

func tdengineDSN(p dbParams) string {
	return p.User + ":" + p.Password + "@http(" + net.JoinHostPort(p.Host, strconv.Itoa(p.Port)) + ")/" + p.Database
}

func TestTDEngineSink(t *testing.T) {
	p := tdengineParams(t)
	open := func(ctx context.Context) (*sqlsink.DB, error) { return openTDEngine(ctx, p) }
	testSQLSink(t, open, openRaw(t, tdengineDriver, tdengineDSN(p)))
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
	raw := openRaw(t, tdengineDriver, tdengineDSN(p))
	// The ledger remembers a table name, so every run takes a new one.
	table := "keyed_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	t.Cleanup(func() {
		for _, name := range []string{table, table + "_inverters", table + "_gas"} {
			if _, dropErr := raw.ExecContext(context.WithoutCancel(ctx), "DROP TABLE IF EXISTS "+name); dropErr != nil {
				t.Errorf("drop %s: %v", name, dropErr)
			}
		}
	})
	solar := newStore(t, sqlsink.NewSolarStore, db, table)
	gas := newStore(t, sqlsink.NewGasStore, db, table+"_gas")
	const (
		phase       = `it's \ 1?`
		quotedPhase = `'it\'s \\ 1?'`
		// reading needs more than the six decimals that the REST driver writes.
		reading = 0.123456789
	)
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
			gasReading := domain.GasReading{SerialNo: serial, CapturedAt: data.ReadingTime, ReadingM3: reading}
			if err = gas.StoreGasReading(ctx, gasReading); err != nil {
				t.Fatalf("StoreGasReading: %v", err)
			}
		}
	}

	for query, want := range map[string]float64{
		"SELECT COUNT(*), SUM(watts) FROM " + table + "_inverters WHERE phase = " + quotedPhase: 400,
		"SELECT COUNT(*), MAX(reading_m3) FROM " + table + "_gas":                               reading,
	} {
		var rows int
		var value float64
		if err = raw.QueryRowContext(ctx, query).Scan(&rows, &value); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if rows != 2 || value != want {
			t.Errorf("%s: got %d rows with value %v, want 2 rows with value %v", query, rows, value, want)
		}
	}
}
