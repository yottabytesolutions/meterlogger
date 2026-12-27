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

// TestQuestDBInverterKey stores the same inverter report twice.
func TestQuestDBInverterKey(t *testing.T) {
	p := paramsFromEnv(t, "QUESTDB", 9009, "", "")
	cfg := qdb.Config{Host: p.Host, Port: p.Port, HTTPPort: envInt(t, "QUESTDB_HTTP_PORT", 9000)}
	client, err := qdb.NewDBClient(t.Context(), cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	table := "solar_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	store := qdb.NewQuestDBSolarWriter(t.Context(), client, table, testLogger())
	data := solarData()
	for _, watts := range []int{100, 200} {
		data.Inverters[0].LastReportedWatts = watts
		if err = store.StoreSolarData(t.Context(), data); err != nil {
			t.Fatal(err)
		}
		if err = store.Flush(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	// QuestDB applies ILP rows asynchronously.
	var got string
	for range 50 {
		got = questDBRows(t, cfg, "SELECT count(), last(Watts) FROM "+table+"_inverters")
		if got == "[[1,200]]" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Errorf("got count and watts %s, want [[1,200]]", got)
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
