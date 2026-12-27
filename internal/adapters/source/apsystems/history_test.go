package apsystems

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const (
	noDataEnergy = `{"energy":[],"total_energy":"0","subtitle":"No Data"}`
	noDataDay    = `{"power":[],"today_energy":"0","subtitle":"No Data"}`
)

func serveHistory(t *testing.T, respond func(path, date, period string) string) *ECUReader {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == homePath {
			_, _ = io.WriteString(w, homeFixture)
			return
		}
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, respond(r.URL.Path, r.PostFormValue("date"), r.PostFormValue("period")))
	}))
	t.Cleanup(server.Close)
	reader := NewECUReader(server.URL)
	reader.historyPause = 0
	return reader
}

func amsterdam(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestReadSolarHistory(t *testing.T) {
	today := domain.DateOf(time.Now().In(amsterdam(t)))
	oldest := domain.Date{Year: today.Year - 3, Month: time.May, Day: 1}
	reader := serveHistory(t, func(_, date, _ string) string {
		until, _ := time.Parse(time.DateOnly, date)
		switch {
		case until.Year() == today.Year-1: // a year without data within the history
			return noDataEnergy
		case until.Year() >= oldest.Year:
			return fmt.Sprintf(`{"energy":[{"date":"%d\/04","energy":0},{"date":"%d\/05","energy":7.5}]}`,
				until.Year(), until.Year())
		}
		return noDataEnergy
	})

	history, err := reader.ReadSolarHistory(context.Background())
	if err != nil {
		t.Fatalf("ReadSolarHistory: %v", err)
	}
	if history.First != oldest {
		t.Errorf("first day = %s, want %s", history.First, oldest)
	}
	if history.GatewaySerial != "204000000001" || history.LifetimeWh != 34462660 {
		t.Errorf("unexpected gateway: %+v", history)
	}
}

func TestReadSolarDay(t *testing.T) {
	loc := amsterdam(t)
	date := domain.Date{Year: 2026, Month: time.June, Day: 21}
	sample := func(at time.Time) string {
		return fmt.Sprintf(`{"power":[{"time":%d,"each_system_power":9}],"today_energy":"24.80"}`, at.UnixMilli())
	}
	tests := map[string]struct {
		response string
		samples  int
		wantWh   float64
		wantErr  string
	}{
		"data":        {sample(date.Start(loc)), 1, 24800, ""},
		"no data":     {noDataDay, 0, 0, ""},
		"other day":   {sample(date.AddDays(1).Start(loc)), 0, 0, "does not belong to 2026-06-21"},
		"not JSON":    {"<html>", 0, 0, "parse " + dayPath},
		"no total":    {`{"power":[]}`, 0, 0, "parse production"},
		"empty reply": {"", 0, 0, "parse " + dayPath},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			reader := serveHistory(t, func(string, string, string) string { return tt.response })
			day, err := reader.ReadSolarDay(context.Background(), domain.SolarHistory{Location: loc}, date)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadSolarDay: %v", err)
			}
			if len(day.Samples) != tt.samples || day.ProductionWh != tt.wantWh || !day.Start.Equal(date.Start(loc)) {
				t.Errorf("unexpected day: %+v", day)
			}
		})
	}
}

func TestReadSolarDay_StopsWhileWaiting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader := NewECUReader("http://127.0.0.1:1")
	reader.historyPause = time.Hour
	if _, err := reader.ReadSolarDay(ctx, domain.SolarHistory{}, domain.Date{}); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
}

func TestReadSolarDay_ConfirmsEmptyDay(t *testing.T) {
	tests := map[string]struct {
		listed  string
		wantErr bool
	}{
		"nothing listed":          {noDataEnergy, false},
		"production of other day": {`{"energy":[{"date":"06\/20","energy":9},{"date":"06\/21","energy":0}]}`, false},
		"production listed":       {`{"energy":[{"date":"06\/21","energy":24.8}]}`, true},
		"list unavailable":        {"", true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			reader := serveHistory(t, func(path, _, _ string) string {
				if path == dayPath {
					return noDataDay
				}
				return tt.listed
			})
			history := domain.SolarHistory{Location: amsterdam(t)}
			date := domain.Date{Year: 2026, Month: time.June, Day: 21}
			if _, err := reader.ReadSolarDay(context.Background(), history, date); (err != nil) != tt.wantErr {
				t.Errorf("error = %v, want error %t", err, tt.wantErr)
			}
		})
	}
}
