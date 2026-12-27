//go:build integration

package integration

import (
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/qdb"
	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

// TestQuestDBSink stores every reading twice and checks that each replaced
// itself.
func TestQuestDBSink(t *testing.T) {
	p := paramsFromEnv(t, "QUESTDB", 9009, "", "")
	cfg := qdb.Config{Host: p.Host, Port: p.Port, HTTPPort: envInt(t, "QUESTDB_HTTP_PORT", 9000)}
	qdb.ReplaceRowsByKey(t.Context(), cfg, slices.Concat(
		qdb.HeatKeys("heat"), qdb.GridKeys("grid"),
		qdb.SubdeviceKeys("gas"), qdb.SubdeviceKeys("water"), qdb.SubdeviceKeys("thermal"),
		qdb.SolarKeys("solar"), qdb.DucoKeys("duco"),
	), testLogger())
	for _, round := range migrationRounds() {
		t.Run(round, func(t *testing.T) {
			ctx := t.Context()
			client, err := qdb.NewDBClient(ctx, cfg, testLogger())
			if err != nil {
				t.Fatal(err)
			}
			storeFlushClose(ctx, t, sinkStores{
				heat:    qdb.NewQuestDBHeatTelegramWriter(client, "heat", testLogger()),
				grid:    qdb.NewQuestDBGridWriter(client, "grid", testLogger()),
				gas:     qdb.NewQuestDBGasWriter(client, "gas", testLogger()),
				water:   qdb.NewQuestDBWaterWriter(client, "water", testLogger()),
				thermal: qdb.NewQuestDBThermalWriter(client, "thermal", testLogger()),
				solar:   qdb.NewQuestDBSolarWriter(client, "solar", testLogger()),
				duco:    qdb.NewDucoQuestDBRepository(client, "duco", testLogger()),
			})
		})
	}

	// ILP over TCP confirms nothing: wait until every table has a row, and then
	// for the rows of the second round.
	for _, table := range storedTables() {
		for range 100 {
			if questDBRows(t, cfg, "SELECT count() FROM "+table) != "[[0]]" {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	time.Sleep(2 * time.Second)
	for _, table := range storedTables() {
		if got := questDBRows(t, cfg, "SELECT count() FROM "+table); got != "[[1]]" {
			t.Errorf("table %s: got %s rows, want 1", table, got)
		}
	}
}

// TestQuestDBSolarHistory stores days twice, as a backfill does that is
// interrupted and resumed, and reads back what the next run decides on.
func TestQuestDBSolarHistory(t *testing.T) {
	p := paramsFromEnv(t, "QUESTDB", 9009, "", "")
	cfg := qdb.Config{Host: p.Host, Port: p.Port, HTTPPort: envInt(t, "QUESTDB_HTTP_PORT", 9000)}
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	// The tables outlive a run. A serial per run keeps the runs apart.
	serial := "ECU-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	store := qdb.NewSolarHistoryStore(cfg, "history", testLogger())
	t.Cleanup(func() { closeDB(t, store) })

	date := func(month time.Month, day int) domain.Date { return domain.Date{Year: 2026, Month: month, Day: day} }
	// The first and the last sample of a day are in another day in UTC, and in
	// another day in the wrong one of the two offsets of a day that changes it.
	edges := func(d domain.Date, wh float64) domain.SolarDay {
		return domain.SolarDay{Date: d, ProductionWh: wh, Samples: []domain.PowerSample{
			{Time: d.Start(loc).Add(30 * time.Minute), Watt: 1},
			{Time: d.Start(loc).Add(12 * time.Hour), Watt: 250},
			{Time: d.AddDays(1).Start(loc).Add(-30 * time.Minute), Watt: 2},
		}}
	}
	days := []domain.SolarDay{
		edges(date(time.June, 21), 1000),
		edges(date(time.March, 29), 2000),
		edges(date(time.October, 25), 3000),
		{Date: date(time.June, 22)},
	}
	failed := date(time.June, 23)
	lastAttempt := date(time.June, 25).Start(loc).Add(time.Hour)

	for _, round := range migrationRounds() {
		if err = store.PrepareSolarArchive(ctx); err != nil {
			t.Fatalf("%s: PrepareSolarArchive: %v", round, err)
		}
		for _, day := range days {
			if err = store.StoreSolarDay(ctx, serial, loc, day); err != nil {
				t.Fatalf("%s: StoreSolarDay %s: %v", round, day.Date, err)
			}
		}
	}
	for _, at := range []time.Time{lastAttempt.AddDate(0, 0, -1), lastAttempt, lastAttempt} {
		failure := domain.SolarCopyFailure{Date: failed, Time: at, Reason: "unusable answer"}
		if err = store.RecordSolarCopyFailure(ctx, serial, loc, failure); err != nil {
			t.Fatalf("RecordSolarCopyFailure: %v", err)
		}
	}
	for _, table := range []string{"history_power", "history_energy_daily", "history_backfill_failures"} {
		questDBRows(t, cfg, "SELECT wait_wal_table('"+table+"')")
	}

	archive, err := store.ReadSolarArchive(ctx, serial, loc)
	if err != nil {
		t.Fatalf("ReadSolarArchive: %v", err)
	}
	wantWh := map[domain.Date]float64{
		date(time.June, 21): 1000, date(time.March, 29): 2000, date(time.October, 25): 3000, date(time.June, 22): 0,
	}
	if !maps.Equal(archive.ProductionWh, wantWh) {
		t.Errorf("complete days = %v, want %v", archive.ProductionWh, wantWh)
	}
	wantFailures := map[domain.Date]domain.SolarCopyFailures{failed: {Count: 2, Last: domain.DateOf(lastAttempt)}}
	if !maps.Equal(archive.Failures, wantFailures) {
		t.Errorf("failures = %v, want %v", archive.Failures, wantFailures)
	}
	for table, want := range map[string]string{"history_power": "[[9]]", "history_energy_daily": "[[4]]"} {
		query := "SELECT count() FROM " + table + " WHERE EnvoySerialNumber = '" + serial + "'"
		if got := questDBRows(t, cfg, query); got != want {
			t.Errorf("%s holds %s rows, want %s", table, got, want)
		}
	}
}

func questDBRows(t *testing.T, cfg qdb.Config, query string) string {
	t.Helper()
	address := url.URL{
		Scheme: "http", Host: net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.HTTPPort)),
		Path: "/exec", RawQuery: url.Values{"query": {query}}.Encode(),
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var result struct {
		Dataset json.RawMessage `json:"dataset"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return string(result.Dataset)
}
