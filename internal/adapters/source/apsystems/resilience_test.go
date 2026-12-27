package apsystems

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

func servePages(w http.ResponseWriter, r *http.Request) {
	page := homeFixture
	if r.URL.Path == realtimePath {
		page = realtimeHead + onlineRows + realtimeTail
	}
	_, _ = io.WriteString(w, page)
}

func status(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
}

func dropConnection(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

func truncatePage(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Length", "5000")
	_, _ = io.WriteString(w, homeFixture[:200])
}

func TestReadSolarData_ClassifiesUnavailability(t *testing.T) {
	tests := []struct {
		name        string
		handler     http.HandlerFunc
		unavailable bool
	}{
		{"internal error", status(http.StatusInternalServerError), true},
		{"service unavailable", status(http.StatusServiceUnavailable), true},
		{"connection dropped", dropConnection, true},
		{"page truncated", truncatePage, true},
		{"not an ECU", status(http.StatusNotFound), false},
		{"unusable page", func(http.ResponseWriter, *http.Request) {}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			defer server.Close()
			_, err := NewECUReader(server.URL, discardLogger()).ReadSolarData(t.Context())
			if err == nil || errors.Is(err, domain.ErrDeviceUnavailable) != tt.unavailable {
				t.Errorf("error = %v, want unavailable = %v", err, tt.unavailable)
			}
		})
	}
}

func TestReadSolarData_ConnectionRefused(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(servePages))
	server.Close()
	if _, err := NewECUReader(
		server.URL,
		discardLogger(),
	).ReadSolarData(t.Context()); !errors.Is(
		err,
		domain.ErrDeviceUnavailable,
	) {
		t.Errorf("error = %v, want %v", err, domain.ErrDeviceUnavailable)
	}
}

func TestReadSolarData_StopsWaitingWhenCancelled(t *testing.T) {
	received := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(received)
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-received
		cancel()
	}()
	if _, err := NewECUReader(server.URL, discardLogger()).ReadSolarData(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want %v", err, context.Canceled)
	}
}

func TestReadSolarData_ReleasesConnections(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"success":            servePages,
		"unavailable":        status(http.StatusServiceUnavailable),
		"not an ECU":         status(http.StatusNotFound),
		"connection dropped": dropConnection,
		"page truncated":     truncatePage,
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(handler)
			defer server.Close()
			reader := NewECUReader(server.URL, discardLogger())

			// Client and server both keep goroutines per open connection.
			before := runtime.NumGoroutine()
			for range 100 {
				_, _ = reader.ReadSolarData(t.Context())
			}
			reader.client.CloseIdleConnections()

			deadline := time.Now().Add(5 * time.Second)
			for runtime.NumGoroutine() > before {
				if time.Now().After(deadline) {
					t.Fatalf("goroutines grew from %d to %d", before, runtime.NumGoroutine())
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func FuzzParsePages(f *testing.F) {
	f.Add(homeFixture)
	f.Add(realtimeHead + offlineRows + onlineRows + realtimeTail)
	f.Add(strings.ReplaceAll(realtimeHead+onlineRows, "rowspan=2", "rowspan=999999999"))
	f.Fuzz(func(t *testing.T, page string) {
		if status, err := parseHome([]byte(page)); err == nil && status.location == nil {
			t.Error("parseHome returned no time zone and no error")
		}
		channels, err := parseRealtime([]byte(page), time.UTC)
		if err != nil && channels != nil {
			t.Error("parseRealtime returned channels with an error")
		}
	})
}

func BenchmarkParseRealtime(b *testing.B) {
	page := []byte(realtimeHead + strings.Repeat(onlineRows, 8) + realtimeTail)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := parseRealtime(page, time.UTC); err != nil {
			b.Fatal(err)
		}
	}
}
