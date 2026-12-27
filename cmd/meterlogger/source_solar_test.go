package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/stdout"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/source/apsystems"
	"github.com/yottabytesolutions/meterlogger/internal/service"
)

// An ECU set to another language answers every poll with a page that cannot be
// read. Polling it forever would look healthy, so the service must terminate.
func TestSolarMeter_TerminatesOnECUInOtherLanguage(t *testing.T) {
	const toleratedPolls = 5
	terminated := make(chan os.Signal, 1)
	signal.Notify(terminated, syscall.SIGTERM)
	t.Cleanup(func() { signal.Stop(terminated) })

	var mu sync.Mutex
	polls := 0
	polled := func() int {
		mu.Lock()
		defer mu.Unlock()
		return polls
	}
	ecu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		polls++
		mu.Unlock()
		_, _ = io.WriteString(w, `<table><tr><th>ECU-ID</th><td>204000000001</td></tr>
			<tr><th>Gesamterzeugung</th><td>34462.66 kWh</td></tr></table>`)
	}))
	t.Cleanup(ecu.Close)

	availability := service.NewDeviceAvailability("solar gateway")
	svc := service.NewSolarLoggingService(
		apsystems.NewECUReader(ecu.URL, testLogger()), stdout.NewStdoutStore(testLogger()),
		time.Millisecond, time.Hour, testLogger(),
	).WithAvailability(availability)
	go svc.Start(t.Context())

	select {
	case <-terminated:
	case <-time.After(10 * time.Second):
		t.Fatalf("still polling after %d polls", polled())
	}
	if got := polled(); got != toleratedPolls {
		t.Errorf("terminated after %d polls, want %d", got, toleratedPolls)
	}
	if err := availability.Check(t.Context()); err != nil {
		t.Errorf("an ECU that answers is reported as unavailable: %v", err)
	}
}
