package qdb

import (
	"bytes"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestReplaceRowsByKey_IdentifiesRowsByTimeAndDevice(t *testing.T) {
	api := &fakeHTTPAPI{}
	keys := slices.Concat(
		HeatKeys("heat"), GridKeys("grid"), SubdeviceKeys("gas"), SubdeviceKeys("water"), SubdeviceKeys("thermal"),
		SolarKeys("solar"), DucoKeys("duco"),
	)

	ReplaceRowsByKey(t.Context(), startHTTPAPI(t, api), keys, testLogger())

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

func TestReplaceRowsByKey_Failures(t *testing.T) {
	refused := httptest.NewServer(http.NotFoundHandler())
	refused.Close()
	tests := map[string]struct {
		api          http.Handler
		closed       bool
		wantWarnings int
		wantLogged   string
	}{
		"statement fails: the other tables are tried": {
			api: &fakeHTTPAPI{
				answers: map[string]string{`ALTER TABLE "solar"`: `{"error":"not a WAL table"}`},
			},
			wantWarnings: 1,
			wantLogged:   "not a WAL table",
		},
		"no answer: one warning for all tables": {
			api: http.NotFoundHandler(), closed: true,
			wantWarnings: 1, wantLogged: "any table",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			server := httptest.NewServer(tt.api)
			cfg := configFor(t, server)
			if tt.closed {
				server.Close()
			}
			t.Cleanup(server.Close)

			ReplaceRowsByKey(t.Context(), cfg, SolarKeys("solar"), slog.New(slog.NewTextHandler(&log, nil)))

			if got := strings.Count(log.String(), "level=WARN"); got != tt.wantWarnings {
				t.Errorf("%d warnings, want %d: %s", got, tt.wantWarnings, log.String())
			}
			if !strings.Contains(log.String(), tt.wantLogged) {
				t.Errorf("log = %q, want %q", log.String(), tt.wantLogged)
			}
			if api, ok := tt.api.(*fakeHTTPAPI); ok && !slices.ContainsFunc(api.queries, func(query string) bool {
				return strings.Contains(query, `ALTER TABLE "solar_inverters"`)
			}) {
				t.Errorf("the table after the failing one was skipped: %v", api.queries)
			}
		})
	}
}

func TestSQLAPI_RejectsOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"dataset":[["`+strings.Repeat("x", maxSQLResponseBytes)+`"]]}`)
	}))
	t.Cleanup(server.Close)

	_, err := newSQLAPI(configFor(t, server), testLogger()).query(t.Context(), "SELECT 1")
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("error = %v, want one about the size", err)
	}
}
