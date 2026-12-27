package qdb

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

// fakeHTTPAPI answers queries by the first matching fragment and records the
// lines written.
type fakeHTTPAPI struct {
	answers map[string]string
	written []string
}

func (f *fakeHTTPAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		body, _ := io.ReadAll(r.Body)
		f.written = append(f.written, strings.Split(strings.TrimSpace(string(body)), "\n")...)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	for fragment, answer := range f.answers {
		if strings.Contains(r.URL.Query().Get("query"), fragment) {
			if strings.Contains(answer, `"error"`) {
				w.WriteHeader(http.StatusBadRequest)
			}
			_, _ = io.WriteString(w, answer)
			return
		}
	}
	_, _ = io.WriteString(w, `{"ddl":"OK"}`)
}

func newHistoryStore(t *testing.T, api *fakeHTTPAPI) (*SolarHistoryStore, error) {
	t.Helper()
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	return NewSolarHistoryStore(context.Background(), host, portNumber, "solar")
}

func summerDay(t *testing.T, samples int) domain.SolarDay {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	date := domain.Date{Year: 2026, Month: time.June, Day: 21}
	day := domain.SolarDay{GatewaySerial: "ECU1", Date: date, Start: date.Start(loc)}
	for i := range samples {
		day.Samples = append(
			day.Samples,
			domain.PowerSample{Time: day.Start.Add(time.Duration(i) * time.Hour), Watt: 5},
		)
	}
	return day
}

func TestSolarHistoryStore_CompleteSolarDays(t *testing.T) {
	store, err := newHistoryStore(t, &fakeHTTPAPI{answers: map[string]string{
		"to_timezone": `{"dataset":[["2026-06-21T00:00:00.000000Z",200],["2026-06-22T00:00:00.000000Z",199]]}`,
		"SampleCount FROM": `{"dataset":[["2026-06-20T22:00:00.000000Z",24800.0,200],
			["2026-06-21T22:00:00.000000Z",9000.0,200],["2026-06-22T22:00:00.000000Z",0.0,0]]}`,
	}})
	if err != nil {
		t.Fatal(err)
	}
	loc := summerDay(t, 0).Start.Location()
	got, err := store.CompleteSolarDays(context.Background(), "ECU1", loc)
	if err != nil {
		t.Fatalf("CompleteSolarDays: %v", err)
	}
	june := func(day int) domain.Date { return domain.Date{Year: 2026, Month: time.June, Day: day} }
	if len(got) != 2 || got[june(21)] != 24800 {
		t.Errorf("complete days = %v, want June 21 and the empty June 23", got)
	}
	if _, ok := got[june(22)]; ok {
		t.Error("June 22 lacks a sample but counts as complete")
	}
}

func TestSolarHistoryStore_StoreSolarDay(t *testing.T) {
	tests := map[string]struct {
		samples  int
		stored   string
		wantRows int
		wantErr  bool
	}{
		"complete":         {3, `{"dataset":[[3]]}`, 4, false},
		"empty day":        {0, "", 1, false},
		"samples missing":  {3, `{"dataset":[[2]]}`, 3, true},
		"count fails":      {3, `{"error":"table is suspended"}`, 3, true},
		"no count":         {3, `{"dataset":[]}`, 3, true},
		"unexpected value": {3, `{"dataset":[["a"]]}`, 3, true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			api := &fakeHTTPAPI{answers: map[string]string{"SELECT count()": tt.stored}}
			store, err := newHistoryStore(t, api)
			if err != nil {
				t.Fatal(err)
			}
			err = store.StoreSolarDay(context.Background(), summerDay(t, tt.samples))
			if (err != nil) != tt.wantErr {
				t.Errorf("error = %v, want error %t", err, tt.wantErr)
			}
			if len(api.written) != tt.wantRows {
				t.Errorf("wrote %d rows, want %d: %v", len(api.written), tt.wantRows, api.written)
			}
			if tt.samples == 0 && strings.Contains(api.written[0], "ProductionWattHours") {
				t.Errorf("a day without data has a production: %s", api.written[0])
			}
		})
	}
}

func TestNewSolarHistoryStore_Fails(t *testing.T) {
	if _, err := newHistoryStore(
		t,
		&fakeHTTPAPI{answers: map[string]string{"CREATE": `{"error":"denied"}`}},
	); err == nil {
		t.Error("expected an error when the tables cannot be created")
	}
	if _, err := newHistoryStore(t, &fakeHTTPAPI{answers: map[string]string{"CREATE": "<html>"}}); err == nil {
		t.Error("expected an error for a reply that is not JSON")
	}
}

func TestQuote(t *testing.T) {
	if got := quote("a'b"); got != "'a''b'" {
		t.Errorf("quote = %s", got)
	}
}
