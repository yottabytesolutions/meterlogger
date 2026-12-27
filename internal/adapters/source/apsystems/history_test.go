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
	reader := NewECUReader(server.URL, discardLogger())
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
		"data":      {sample(date.Start(loc)), 1, 24800, ""},
		"no data":   {noDataDay, 0, 0, ""},
		"other day": {sample(date.AddDays(1).Start(loc)), 0, 0, "does not belong to 2026-06-21"},
		"same time twice": {
			fmt.Sprintf(`{"power":[{"time":%[1]d,"each_system_power":9},{"time":%[1]d,"each_system_power":8}],
				"today_energy":"1"}`, date.Start(loc).UnixMilli()), 0, 0, "two samples",
		},
		"no total": {`{"power":[]}`, 0, 0, "parse production"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			reader := serveHistory(t, func(string, string, string) string { return tt.response })
			day, err := reader.ReadSolarDay(context.Background(), date, loc)
			if tt.wantErr != "" {
				if !errors.Is(err, domain.ErrSolarDayUnusable) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want an unusable day with %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadSolarDay: %v", err)
			}
			if len(day.Samples) != tt.samples || day.ProductionWh != tt.wantWh || day.Date != date {
				t.Errorf("unexpected day: %+v", day)
			}
		})
	}
}

// capturedDay is the answer of an ECU-3 with software V4.1, set to
// Europe/Amsterdam, without its older samples. At the same moment its page with
// current readings showed 2026-12-27 13:36:03 as the last report.
const capturedDay = `{"power":[{"time":1798374363000,"each_system_power":422},{"time":1798374663000,"each_system_power":391},{"time":1798374963000,"each_system_power":239}],"today_energy":"1.83","subtitle":""}`

func TestReadSolarDay_SampleTimesAreUTC(t *testing.T) {
	loc := amsterdam(t)
	reader := serveHistory(t, func(string, string, string) string { return capturedDay })
	day, err := reader.ReadSolarDay(t.Context(), domain.Date{Year: 2026, Month: time.December, Day: 27}, loc)
	if err != nil {
		t.Fatalf("ReadSolarDay: %v", err)
	}
	last := day.Samples[len(day.Samples)-1]
	if want := time.Date(2026, time.December, 27, 13, 36, 3, 0, loc); !last.Time.Equal(want) {
		t.Errorf("last sample at %v, want %v", last.Time, want)
	}
}

func TestReadSolarDay_StopsWhileWaiting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader := NewECUReader("http://127.0.0.1:1", discardLogger())
	reader.historyPause = time.Hour
	if _, err := reader.ReadSolarDay(ctx, domain.Date{}, time.UTC); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
}

func TestReadSolarDay_AnswerThatIsNotJSONSaysNothingAboutTheDay(t *testing.T) {
	date := domain.Date{Year: 2026, Month: time.June, Day: 21}
	tests := map[string]func(path string) string{
		"error page":         func(string) string { return "<html>" },
		"empty reply":        func(string) string { return "" },
		"truncated":          func(string) string { return `{"power":[{"time":17` },
		"day list is absent": func(path string) string { return map[string]string{dayPath: noDataDay}[path] },
	}
	for name, answer := range tests {
		t.Run(name, func(t *testing.T) {
			reader := serveHistory(t, func(path, _, _ string) string { return answer(path) })
			_, err := reader.ReadSolarDay(context.Background(), date, amsterdam(t))
			if !errors.Is(err, domain.ErrDeviceUnavailable) || errors.Is(err, domain.ErrSolarDayUnusable) {
				t.Errorf("error = %v, want the gateway unavailable and the day not unusable", err)
			}
		})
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
		"other day labels": {
			`{"energy":[{"date":"2026-06-20","energy":9},{"date":"2026-06-21","energy":9}]}`,
			true,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			reader := serveHistory(t, func(path, _, _ string) string {
				if path == dayPath {
					return noDataDay
				}
				return tt.listed
			})
			date := domain.Date{Year: 2026, Month: time.June, Day: 21}
			_, err := reader.ReadSolarDay(context.Background(), date, amsterdam(t))
			if errors.Is(err, domain.ErrSolarDayUnusable) != tt.wantErr {
				t.Errorf("error = %v, want an unusable day: %t", err, tt.wantErr)
			}
		})
	}
}

func TestReadSolarDay_UnansweredRequestSaysNothingAboutTheDay(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"overloaded":  status(http.StatusServiceUnavailable),
		"no endpoint": status(http.StatusNotFound),
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(handler)
			defer server.Close()
			reader := NewECUReader(server.URL, discardLogger())
			reader.historyPause = 0
			_, err := reader.ReadSolarDay(t.Context(), domain.Date{Year: 2026, Month: time.June, Day: 21}, time.UTC)
			if err == nil || errors.Is(err, domain.ErrSolarDayUnusable) {
				t.Errorf("error = %v, want one that is not about the day", err)
			}
		})
	}
}

func TestReadSolarHistory_EndsOnECUThatAlwaysHasData(t *testing.T) {
	today := domain.DateOf(time.Now().In(amsterdam(t)))
	answers := map[string]func(until time.Time) string{
		"ignores the date": func(time.Time) string {
			return fmt.Sprintf(`{"energy":[{"date":"%d\/01","energy":7.5}]}`, today.Year)
		},
		"every year": func(until time.Time) string {
			return fmt.Sprintf(`{"energy":[{"date":"%d\/01","energy":7.5}]}`, until.Year())
		},
	}
	wantFirst := map[string]int{"ignores the date": today.Year, "every year": today.Year - maxHistoryYears + 1}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			requests := 0
			reader := serveHistory(t, func(_, date, _ string) string {
				requests++
				until, _ := time.Parse(time.DateOnly, date)
				return answer(until)
			})
			history, err := reader.ReadSolarHistory(t.Context())
			if err != nil {
				t.Fatalf("ReadSolarHistory: %v", err)
			}
			if history.First.Year != wantFirst[name] || requests > maxHistoryYears {
				t.Errorf("history starts in %d after %d requests, want %d within %d requests",
					history.First.Year, requests, wantFirst[name], maxHistoryYears)
			}
		})
	}
}
