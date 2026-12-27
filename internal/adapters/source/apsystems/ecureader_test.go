package apsystems

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

// Page fragments follow the markup of an ECU-3 running software V4.1,
// including the <div> elements the ECU places between table rows.
const (
	homeFixture = `<!DOCTYPE html><html><body><table class="table"><tbody>
<tr><!-- ECU ID --><th scope="row">ECU ID</th><td>204000000001</td></tr>
<tr><th scope="row">Lifetime generation</th><td>34462.66 kWh </td></tr>
<tr><th scope="row">Last System Power</th><td>514 W </td></tr>
<tr><th scope="row">Generation of Current Day</th><td>1.16 kWh </td></tr>
<tr><th scope="row">Number of Inverters</th><td>8</td></tr>
<tr><th scope="row">Last Number of Inverters Online</th><td>2</td></tr>
<tr><th scope="row">Current Time Zone</th><td>Europe/Amsterdam</td></tr>
</tbody></table></body></html>`

	realtimeHead = `<!DOCTYPE html><html><body><table class="table"><thead><tr>
<th scope="col">Inverter ID</th><th scope="col">Current Power</th><th scope="col">Grid Frequency</th>
<th scope="col">Grid Voltage</th><th scope="col">Temperature</th><th scope="col">Reporting Time</th>
</tr></thead><tbody>`
	realtimeTail = `</tbody></table></body></html>`

	offlineRows = `<div><tr class='active'><td>404000000001-A </td><td>- </td><td rowspan=2>- </td>
<td>- </td><td rowspan=2>- </td><td rowspan=2> -
 </td></tr><tr class='active'><td>404000000001-B </td><td>- </td><td>- </td></tr></div>`
	onlineRows = `<div><tr ><td>404000000002-A </td><td> 65 W </td><td rowspan=2> 50.1 Hz </td>
<td> 219 V </td><td rowspan=2> 11 &#176;C </td><td rowspan=2> 2026-12-16 16:11:08
 </td></tr><tr ><td>404000000002-B </td><td> 0 W </td><td> 220 V </td></tr></div>`
)

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

func serveECU(t *testing.T, pages map[string]string) *ECUReader {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, ok := pages[r.URL.Path]
		if !ok || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, page)
	}))
	t.Cleanup(server.Close)
	return NewECUReader(server.URL+"/", discardLogger())
}

func TestReadSolarData(t *testing.T) {
	reader := serveECU(t, map[string]string{
		homePath:     homeFixture,
		realtimePath: realtimeHead + offlineRows + onlineRows + realtimeTail,
	})
	data, err := reader.ReadSolarData(context.Background())
	if err != nil {
		t.Fatalf("ReadSolarData: %v", err)
	}
	if data.Gateway.Serial != "204000000001" || data.ProductionWh != 34462660 || data.Watt != 514 ||
		data.PanelCount != 2 {
		t.Errorf("unexpected totals: %+v", data)
	}
	if len(data.Gateway.InverterMetrics) != 4 || data.Gateway.Manufacturer != "APsystems" || data.ReadingTime.IsZero() {
		t.Errorf("unexpected gateway metadata: %+v", data)
	}

	reportTime := time.Date(2026, 12, 16, 15, 11, 8, 0, time.UTC)
	want := []domain.InverterDetails{
		{
			SerialNumber: "404000000002-A", Chaneid: 1, Producing: true, LastReportedWatts: 65, ACVoltage: 219,
		},
		{
			SerialNumber: "404000000002-B", Chaneid: 2, Producing: false, LastReportedWatts: 0, ACVoltage: 220,
		},
	}
	if len(data.Inverters) != len(want) {
		t.Fatalf("got %d inverter channels, want %d", len(data.Inverters), len(want))
	}
	for i, w := range want {
		got := data.Inverters[i]
		if got.SerialNumber != w.SerialNumber || got.Chaneid != w.Chaneid || got.Producing != w.Producing ||
			got.LastReportedWatts != w.LastReportedWatts || got.ACVoltage != w.ACVoltage {
			t.Errorf("channel %d = %+v, want %+v", i, got, w)
		}
		if got.ACFrequency != 50.1 || got.TemperatureC != 11 || !got.ReportTime.Equal(reportTime) ||
			!got.Communicating || !got.Operating {
			t.Errorf("channel %d shared values = %+v", i, got)
		}
	}
}

func TestReadSolarData_AfterDark(t *testing.T) {
	for name, rows := range map[string]string{"empty table": "", "placeholders only": offlineRows} {
		t.Run(name, func(t *testing.T) {
			reader := serveECU(t, map[string]string{
				homePath: homeFixture, realtimePath: realtimeHead + rows + realtimeTail,
			})
			data, err := reader.ReadSolarData(context.Background())
			if err != nil {
				t.Fatalf("ReadSolarData: %v", err)
			}
			if len(data.Inverters) != 0 {
				t.Errorf("got %d inverter channels, want none", len(data.Inverters))
			}
		})
	}
}

func TestReadSolarData_Errors(t *testing.T) {
	realtime := realtimeHead + onlineRows + realtimeTail
	replaceHome := func(old, replacement string) string { return strings.Replace(homeFixture, old, replacement, 1) }
	replaceRows := func(old, replacement string) string { return strings.Replace(realtime, old, replacement, 1) }

	tests := []struct {
		name, home, realtime, want string
	}{
		{"home missing", "", realtime, "404"},
		{"realtime missing", homeFixture, "", "404"},
		{"other language", replaceHome("Lifetime generation", "x"), realtime, "must be English"},
		{"bad lifetime", replaceHome("34462.66", "n/a"), realtime, "Lifetime generation"},
		{"lifetime not finite", replaceHome("34462.66", "NaN"), realtime, "Lifetime generation"},
		{"bad power", replaceHome("514", "?"), realtime, "Last System Power"},
		{"bad online count", replaceHome("<td>2</td>", "<td>two</td>"), realtime, "Inverters Online"},
		{"bad time zone", replaceHome("Europe/Amsterdam", "Mars/Base"), realtime, "Current Time Zone"},
		{"no table", homeFixture, "<html></html>", "inverter table not found"},
		{"bad ID", homeFixture, replaceRows("404000000002-A", "404000000002-?"), "no channel letter"},
		{"oversized page", homeFixture, realtime + strings.Repeat(" ", maxPageBytes), "exceeds"},
		{"missing shared cell", homeFixture, replaceRows("<td rowspan=2> 50.1 Hz", "<td> 50.1 Hz"), "unexpected row"},
		{"bad row", homeFixture, realtimeHead + "<tr><td>x</td></tr>" + realtimeTail, "unexpected row"},
		{"bad channel power", homeFixture, replaceRows("65 W", "x W"), "power"},
		{"bad voltage", homeFixture, replaceRows("220 V", "x V"), "voltage"},
		{"bad frequency", homeFixture, replaceRows("50.1 Hz", "x Hz"), "frequency"},
		{"bad temperature", homeFixture, replaceRows("11 &#176;C", "x"), "temperature"},
		{"bad report time", homeFixture, replaceRows("2026-12-16", "16-12-2026"), "report time"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pages := map[string]string{}
			if tt.home != "" {
				pages[homePath] = tt.home
			}
			if tt.realtime != "" {
				pages[realtimePath] = tt.realtime
			}
			_, err := serveECU(t, pages).ReadSolarData(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestReadSolarData_IgnoresOtherTables(t *testing.T) {
	const (
		legend  = `<table><tr><td>Legend</td></tr><tr><td>grey</td><td>offline</td><td>since</td></tr></table>`
		tooltip = `<table><tr><td rowspan=5>signal</td><td>good</td></tr></table>`
	)
	nested := strings.Replace(onlineRows, " 219 V ", " 219 V "+tooltip, 1)
	pages := map[string]string{
		"table before":  strings.Replace(realtimeHead, "<table", legend+"<table", 1) + onlineRows + realtimeTail,
		"table after":   realtimeHead + onlineRows + strings.Replace(realtimeTail, "</table>", "</table>"+legend, 1),
		"table in cell": realtimeHead + nested + onlineRows + realtimeTail,
	}
	for name, page := range pages {
		t.Run(name, func(t *testing.T) {
			channels, err := parseRealtime([]byte(page), time.UTC)
			if err != nil {
				t.Fatalf("parseRealtime: %v", err)
			}
			if want := strings.Count(page, "<tr >"); len(channels) != want {
				t.Errorf("got %d channels, want %d", len(channels), want)
			}
		})
	}
}

func TestChannelNumber(t *testing.T) {
	tests := []struct {
		id      string
		want    int
		wantErr bool
	}{
		{"404000000001-A", 1, false},
		{"404000000001-D", 4, false},
		{"404000000001", 1, false},
		{"404000000001-1", 1, false},
		{"404000000001-12", 12, false},
		{"404000000001-0", 0, true},
		{"404000000001-", 0, true},
		{"404000000001-a", 0, true},
		{"404000000001-AB", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			got, err := channelNumber(tt.id)
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("channelNumber = %d, %v; want %d, error %t", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
