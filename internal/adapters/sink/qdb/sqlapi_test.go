package qdb

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestNewQuestDBSolarWriter_ReplacesInverterRowsByKey(t *testing.T) {
	api := &fakeHTTPAPI{}
	client, _ := newTestDBClient()
	client.cfg = startHTTPAPI(t, api)

	NewQuestDBSolarWriter(t.Context(), client, "solar", testLogger())

	want := `ALTER TABLE "solar_inverters" DEDUP ENABLE UPSERT KEYS(timestamp, InverterSerialNumber)`
	if len(api.queries) != 2 || !strings.HasPrefix(api.queries[0], `CREATE TABLE IF NOT EXISTS "solar_inverters"`) ||
		api.queries[1] != want {
		t.Errorf("queries = %q", api.queries)
	}
	if api.denied {
		t.Error("query without the QuestDB credentials")
	}
}

func TestNewQuestDBSolarWriter_WarnsWithoutHTTPAPI(t *testing.T) {
	client, _ := newTestDBClient()
	client.cfg = startHTTPAPI(t, &fakeHTTPAPI{answers: map[string]string{"DEDUP": `{"error":"not a WAL table"}`}})
	var log bytes.Buffer

	writer := NewQuestDBSolarWriter(t.Context(), client, "solar", slog.New(slog.NewTextHandler(&log, nil)))

	if writer == nil || !strings.Contains(log.String(), "not a WAL table") {
		t.Errorf("writer = %v, log = %q", writer, log.String())
	}
}
