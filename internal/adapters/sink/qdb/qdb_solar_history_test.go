package qdb

import (
	"context"
	"io"
	"maps"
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
	queries []string
	denied  bool

	rejectedWrites int
}

func (f *fakeHTTPAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if user, password, ok := r.BasicAuth(); !ok || user != "admin" || password != "secret" {
		f.denied = true
	}
	if r.Method == http.MethodPost && f.rejectedWrites > 0 {
		f.rejectedWrites--
		http.Error(w, `{"code":"invalid","message":"rejected"}`, http.StatusBadRequest)
		return
	}
	if r.Method == http.MethodPost {
		body, _ := io.ReadAll(r.Body)
		f.written = append(f.written, strings.Split(strings.TrimSpace(string(body)), "\n")...)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	f.queries = append(f.queries, r.URL.Query().Get("query"))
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

func newHistoryStore(t *testing.T, api *fakeHTTPAPI) *SolarHistoryStore {
	t.Helper()
	store := NewSolarHistoryStore(startHTTPAPI(t, api), "solar", testLogger())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return store
}

func startHTTPAPI(t *testing.T, api http.Handler) Config {
	t.Helper()
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	return configFor(t, server)
}

func configFor(t *testing.T, server *httptest.Server) Config {
	t.Helper()
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	return Config{Host: host, HTTPPort: portNumber, User: "admin", Password: "secret"}
}

const gatewaySerial = "ECU1"

func amsterdam(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func summerDay(t *testing.T, samples int) domain.SolarDay {
	t.Helper()
	day := domain.SolarDay{Date: domain.Date{Year: 2026, Month: time.June, Day: 21}}
	for i := range samples {
		day.Samples = append(day.Samples, domain.PowerSample{
			Time: day.Date.Start(amsterdam(t)).Add(time.Duration(i) * time.Hour), Watt: 5,
		})
	}
	return day
}

func TestSolarHistoryStore_ReadSolarArchive(t *testing.T) {
	store := newHistoryStore(t, &fakeHTTPAPI{answers: map[string]string{
		"to_timezone": `{"dataset":[["2026-06-21T00:00:00.000000Z",200],["2026-06-22T00:00:00.000000Z",199]]}`,
		"SampleCount FROM": `{"dataset":[["2026-06-20T22:00:00.000000Z",24800.0,200],
			["2026-06-21T22:00:00.000000Z",9000.0,200],["2026-06-22T22:00:00.000000Z",0.0,0]]}`,
		"_backfill_failures": `{"dataset":[["2026-06-21T22:00:00.000000Z",3,"2026-06-25T22:30:00.000000Z"]]}`,
	}})
	june := func(day int) domain.Date { return domain.Date{Year: 2026, Month: time.June, Day: day} }

	got, err := store.ReadSolarArchive(context.Background(), gatewaySerial, amsterdam(t))
	if err != nil {
		t.Fatalf("ReadSolarArchive: %v", err)
	}
	if want := map[domain.Date]float64{june(21): 24800, june(23): 0}; !maps.Equal(got.ProductionWh, want) {
		t.Errorf("production = %v, want %v without June 22, which lacks a sample", got.ProductionWh, want)
	}
	want := map[domain.Date]domain.SolarCopyFailures{june(22): {Count: 3, Last: june(26)}}
	if !maps.Equal(got.Failures, want) {
		t.Errorf("failures = %v, want %v", got.Failures, want)
	}
}

func TestSolarHistoryStore_ReadSolarArchiveFails(t *testing.T) {
	for _, query := range []string{"to_timezone", "SampleCount FROM", "_backfill_failures\" WHERE"} {
		for _, answer := range []string{`{"error":"denied"}`, `{"dataset":[[1]]}`} {
			store := newHistoryStore(t, &fakeHTTPAPI{answers: map[string]string{query: answer}})
			if _, err := store.ReadSolarArchive(context.Background(), gatewaySerial, time.UTC); err == nil {
				t.Errorf("no error when %q returns %s", query, answer)
			}
		}
	}
}

func TestSolarHistoryStore_ReadSolarArchiveNeedsNamedZone(t *testing.T) {
	api := &fakeHTTPAPI{}
	if _, err := newHistoryStore(t, api).ReadSolarArchive(t.Context(), gatewaySerial, time.Local); err == nil {
		t.Error("no error for a time zone that QuestDB cannot name")
	}
	if len(api.queries) != 0 {
		t.Errorf("queried QuestDB: %v", api.queries)
	}
}

func TestSolarHistoryStore_RecordSolarCopyFailure(t *testing.T) {
	api := &fakeHTTPAPI{}
	day := summerDay(t, 0)
	err := newHistoryStore(t, api).RecordSolarCopyFailure(
		context.Background(), gatewaySerial, amsterdam(t), domain.SolarCopyFailure{
			Date: day.Date, Time: day.Date.Start(amsterdam(t)).Add(time.Hour), Reason: "read: EOF",
		},
	)
	if err != nil {
		t.Fatalf("RecordSolarCopyFailure: %v", err)
	}
	if len(api.written) != 1 ||
		!strings.HasPrefix(api.written[0], "solar_backfill_failures,EnvoySerialNumber=ECU1 Day=1781992800000000t") {
		t.Errorf("unexpected row: %v", api.written)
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
			err := newHistoryStore(t, api).StoreSolarDay(
				context.Background(), gatewaySerial, amsterdam(t), summerDay(t, tt.samples),
			)
			if (err != nil) != tt.wantErr {
				t.Errorf("error = %v, want error %t", err, tt.wantErr)
			}
			if api.denied {
				t.Error("a request lacks the configured credentials")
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

func TestSolarHistoryStore_WritesAgainAfterRejectedWrite(t *testing.T) {
	api := &fakeHTTPAPI{answers: map[string]string{"SELECT count()": `{"dataset":[[3]]}`}, rejectedWrites: 1}
	store := newHistoryStore(t, api)
	day := summerDay(t, 3)

	if err := store.StoreSolarDay(t.Context(), gatewaySerial, amsterdam(t), day); err == nil {
		t.Fatal("no error for a rejected write")
	}
	if err := store.StoreSolarDay(t.Context(), gatewaySerial, amsterdam(t), day); err != nil {
		t.Fatalf("StoreSolarDay after a rejected write: %v", err)
	}
	if len(api.written) != 4 {
		t.Errorf("wrote %d rows, want the 3 samples and the day once: %v", len(api.written), api.written)
	}
}

func TestSolarHistoryStore_PrepareSolarArchive(t *testing.T) {
	tests := map[string]struct {
		answer  string
		wantErr bool
	}{
		"tables created": {`{"ddl":"OK"}`, false},
		"denied":         {`{"error":"denied"}`, true},
		"not JSON":       {"<html>", true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			api := &fakeHTTPAPI{answers: map[string]string{"CREATE": tt.answer}}
			store := newHistoryStore(t, api)
			if len(api.queries) != 0 {
				t.Errorf("the constructor queried QuestDB: %v", api.queries)
			}
			if err := store.PrepareSolarArchive(t.Context()); (err != nil) != tt.wantErr {
				t.Errorf("error = %v, want error %t", err, tt.wantErr)
			}
			if !tt.wantErr && len(api.queries) != 3 {
				t.Errorf("ran %d statements, want one per table: %v", len(api.queries), api.queries)
			}
		})
	}
}

func TestQuote(t *testing.T) {
	if got := quote("a'b"); got != "'a''b'" {
		t.Errorf("quote = %s", got)
	}
}
