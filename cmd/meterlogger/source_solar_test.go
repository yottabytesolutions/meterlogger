package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/stdout"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/source/apsystems"
	"github.com/yottabytesolutions/meterlogger/internal/config"
	"github.com/yottabytesolutions/meterlogger/internal/metrics"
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

	svc := service.NewSolarLoggingService(
		apsystems.NewECUReader(ecu.URL, testLogger()), stdout.NewStdoutStore(testLogger()),
		time.Millisecond, time.Hour, testLogger(),
	)
	availability := svc.Availability()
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

func enphaseToken(t *testing.T, expiresAt time.Time) string {
	t.Helper()
	claims := jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(expiresAt)}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("test-key"))
	if err != nil {
		t.Fatalf("sign test token: %v", err)
	}
	return token
}

func enphaseConfig(change func(*config.EnphaseConfig)) config.Config {
	enphase := config.EnphaseConfig{
		Enabled: true, Measurement: "pv", ScrapeInterval: time.Minute,
		EnvoyURL: "https://envoy.invalid", Serial: "122140012345",
	}
	change(&enphase)
	return config.Config{Enphase: enphase, Stdout: config.StdoutConfig{Enabled: true}}
}

// With Enphase.Token nothing can reach the Enphase cloud, so this probe is
// safe to run against a fake gateway.
func TestProbeSolar_EnphaseWithConfiguredToken(t *testing.T) {
	token := enphaseToken(t, time.Now().AddDate(1, 0, 0))
	answers := map[string]string{
		"/production.json":             `{"production":[{"type":"inverters","activeCount":2,"wNow":300}]}`,
		"/inventory.json":              `[]`,
		"/api/v1/production/inverters": `[]`,
		"/ivp/pdm/device_data":         `{}`,
	}
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, answers[r.URL.Path])
	}))
	t.Cleanup(envoy.Close)
	swapCfg(t, enphaseConfig(func(c *config.EnphaseConfig) { c.EnvoyURL, c.Token = envoy.URL, token }))

	reading, err := probeSolar(t.Context(), testLogger())
	if err != nil {
		t.Fatalf("probeSolar() error: %v", err)
	}
	var data struct {
		PanelCount int     `json:"PanelCount"`
		Watt       float64 `json:"Watt"`
	}
	if err = json.Unmarshal(reading, &data); err != nil || data.PanelCount != 2 || data.Watt != 300 {
		t.Errorf("reading = %s, %v, want 2 panels at 300 W", reading, err)
	}
}

// None of these cases gets as far as a login: the reader is not created.
func TestSolar_UnusableEnphaseTokenSetupStopsTheStart(t *testing.T) {
	corrupt := filepath.Join(t.TempDir(), "enphase.json")
	if err := os.WriteFile(corrupt, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	missingDir := filepath.Join(t.TempDir(), "missing", "enphase.json")
	login := func(tokenFile string) func(*config.EnphaseConfig) {
		return func(c *config.EnphaseConfig) { c.User, c.Password, c.TokenFile = "owner@example.com", "p", tokenFile }
	}
	tests := []struct {
		name    string
		cfg     config.Config
		wantMsg string
	}{
		{"token file in a missing directory", enphaseConfig(login(missingDir)), missingDir},
		{"no token file", enphaseConfig(login("")), "set Enphase.TokenFile"},
		{"corrupt token file", enphaseConfig(login(corrupt)), corrupt},
		{
			"expired configured token",
			enphaseConfig(func(c *config.EnphaseConfig) { c.Token = enphaseToken(t, time.Now().Add(-time.Hour)) }),
			"Enphase.Token expired",
		},
		{
			"unreadable configured token",
			enphaseConfig(func(c *config.EnphaseConfig) { c.Token = "not-a-token" }),
			"Enphase.Token",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			swapCfg(t, tt.cfg)

			if _, err := probeSolar(
				t.Context(),
				testLogger(),
			); err == nil ||
				!strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("probeSolar() error = %v, want it to contain %q", err, tt.wantMsg)
			}

			exitCode := swapExit(t)
			runSolarMeter(t.Context(), testLogger(), nil, metrics.NewNoop(), dbConnections{})
			if code := exitCode(); code == nil || *code != 1 {
				t.Errorf("runSolarMeter() exit code = %v, want 1", code)
			}
		})
	}
}
