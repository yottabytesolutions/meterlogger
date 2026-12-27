package qdb

import (
	"bytes"
	"log/slog"
	"maps"
	"regexp"
	"strings"
	"testing"
)

func TestWriters_IdentifyRowsByTimeAndDevice(t *testing.T) {
	api := &fakeHTTPAPI{}
	client, _ := newTestDBClient()
	client.cfg = startHTTPAPI(t, api)

	NewQuestDBHeatTelegramWriter(t.Context(), client, "heat", testLogger())
	NewQuestDBGridWriter(t.Context(), client, "grid", testLogger())
	NewQuestDBGasWriter(t.Context(), client, "gas", testLogger())
	NewQuestDBWaterWriter(t.Context(), client, "water", testLogger())
	NewQuestDBThermalWriter(t.Context(), client, "thermal", testLogger())
	NewQuestDBSolarWriter(t.Context(), client, "solar", testLogger())
	NewDucoQuestDBRepository(t.Context(), client, "duco", testLogger())

	upsertKeys := regexp.MustCompile(`^ALTER TABLE "(\w+)" DEDUP ENABLE UPSERT KEYS\(timestamp, (\w+)\)$`)
	got := map[string]string{}
	for _, query := range api.queries {
		if match := upsertKeys.FindStringSubmatch(query); match != nil {
			got[match[1]] = match[2]
		}
	}
	const subdevice, node = "serial_no", "node"
	want := map[string]string{
		"heat": "serial", "grid": "Serienummer",
		"gas": subdevice, "water": subdevice, "thermal": subdevice,
		"solar": "EnvoySerialNumber", "solar_inverters": "InverterSerialNumber",
		"duco_box_general": "rfHomeId", "duco_node": node, "duco_box_node": node, "duco_valve": node,
	}
	if !maps.Equal(got, want) {
		t.Errorf("keys = %v, want %v", got, want)
	}
	if api.denied {
		t.Error("query without the QuestDB credentials")
	}
}

func TestReplaceRowsByKey_WarnsWithoutHTTPAPI(t *testing.T) {
	var log bytes.Buffer
	client, _ := newTestDBClient()
	client.logger = slog.New(slog.NewTextHandler(&log, nil))
	client.cfg = startHTTPAPI(t, &fakeHTTPAPI{answers: map[string]string{"DEDUP": `{"error":"not a WAL table"}`}})

	client.replaceRowsByKey(t.Context(), "solar", "EnvoySerialNumber")

	if !strings.Contains(log.String(), "not a WAL table") {
		t.Errorf("log = %q", log.String())
	}
}
