//go:build integration

package integration

import (
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/qdb"
)

// TestQuestDBSink stores every reading twice and checks that each replaced
// itself.
func TestQuestDBSink(t *testing.T) {
	p := paramsFromEnv(t, "QUESTDB", 9009, "", "")
	cfg := qdb.Config{Host: p.Host, Port: p.Port, HTTPPort: envInt(t, "QUESTDB_HTTP_PORT", 9000)}
	for _, round := range migrationRounds() {
		t.Run(round, func(t *testing.T) {
			ctx := t.Context()
			client, err := qdb.NewDBClient(ctx, cfg, testLogger())
			if err != nil {
				t.Fatal(err)
			}
			storeFlushClose(ctx, t, sinkStores{
				heat:    qdb.NewQuestDBHeatTelegramWriter(ctx, client, "heat", testLogger()),
				grid:    qdb.NewQuestDBGridWriter(ctx, client, "grid", testLogger()),
				gas:     qdb.NewQuestDBGasWriter(ctx, client, "gas", testLogger()),
				water:   qdb.NewQuestDBWaterWriter(ctx, client, "water", testLogger()),
				thermal: qdb.NewQuestDBThermalWriter(ctx, client, "thermal", testLogger()),
				solar:   qdb.NewQuestDBSolarWriter(ctx, client, "solar", testLogger()),
				duco:    qdb.NewDucoQuestDBRepository(ctx, client, "duco", testLogger()),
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
