package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

func (m *mockSolarReader) set(data domain.SolarData, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data, m.readErr = data, err
}

func (m *mockSolarRepo) counts() (int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inverters := 0
	for _, data := range m.stored {
		inverters += len(data.Inverters)
	}
	return len(m.stored), inverters
}

func replaceProcessKiller(t *testing.T, killer func()) {
	t.Helper()
	original := processKiller
	processKiller = killer
	t.Cleanup(func() { processKiller = original })
}

func TestSolarLoggingService_SurvivesDayLongOutage(t *testing.T) {
	replaceProcessKiller(t, func() { t.Error("outage terminated the process") })
	synctest.Test(t, func(t *testing.T) {
		reader := &mockSolarReader{readErr: domain.ErrDeviceUnavailable}
		repo := &mockSolarRepo{}
		svc := NewSolarLoggingService(reader, repo, time.Minute, time.Minute, testLogger())
		go svc.Start(t.Context())

		time.Sleep(24*time.Hour + time.Second)
		if snapshots, _ := repo.counts(); snapshots != 0 {
			t.Fatalf("stored %d snapshots during the outage, want none", snapshots)
		}

		reader.set(domain.SolarData{Inverters: []domain.InverterDetails{inv("a", time.Now())}}, nil)
		time.Sleep(10 * time.Minute)
		if snapshots, inverters := repo.counts(); snapshots != 10 || inverters != 1 {
			t.Errorf("stored %d snapshots and %d inverter rows, want 10 and 1", snapshots, inverters)
		}
	})
}

func TestSolarLoggingService_TerminatesOnUnusableData(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		killed := make(chan struct{})
		replaceProcessKiller(t, func() { close(killed) })
		started := time.Now()
		reader := &mockSolarReader{readErr: errors.New("unusable page")}
		svc := NewSolarLoggingService(reader, &mockSolarRepo{}, time.Minute, time.Hour, testLogger())
		go svc.Start(t.Context())

		<-killed
		if elapsed := time.Since(started); elapsed != maxConsecutiveErrors*time.Minute {
			t.Errorf("terminated after %s, want %d polls", elapsed, maxConsecutiveErrors)
		}
	})
}

func TestSolarLoggingService_RestartWritesEachReportOnce(t *testing.T) {
	reader := &mockSolarReader{data: domain.SolarData{
		Inverters: []domain.InverterDetails{inv("a", time.Now()), inv("b", time.Now())},
	}}
	for range 3 {
		synctest.Test(t, func(t *testing.T) {
			repo := &mockSolarRepo{}
			ctx, cancel := context.WithCancel(t.Context())
			go NewSolarLoggingService(reader, repo, time.Minute, time.Hour, testLogger()).Start(ctx)

			time.Sleep(5*time.Minute + time.Second)
			cancel()
			synctest.Wait()
			if snapshots, inverters := repo.counts(); snapshots != 5 || inverters != 2 {
				t.Errorf("stored %d snapshots and %d inverter rows, want 5 and 2", snapshots, inverters)
			}
		})
	}
}

func TestSolarLoggingService_OutageFailsReadinessUntilTheGatewayAnswers(t *testing.T) {
	replaceProcessKiller(t, func() { t.Error("outage terminated the process") })
	tests := map[string]struct {
		inOutage  bool
		readErr   error
		polls     int
		wantReady bool
	}{
		"short outage":          {false, domain.ErrDeviceUnavailable, notReadyAfterUnavailablePolls - 1, true},
		"long outage":           {false, domain.ErrDeviceUnavailable, notReadyAfterUnavailablePolls, false},
		"gateway answers":       {false, nil, notReadyAfterUnavailablePolls, true},
		"gateway answers badly": {false, errors.New("unusable page"), maxConsecutiveErrors - 1, true},
		"outage ends":           {true, nil, 1, true},
		"outage ends badly":     {true, errors.New("unusable page"), 1, true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				availability := NewDeviceAvailability("solar gateway")
				if tt.inOutage {
					reportOutage(availability)
				}
				pollSolarGateway(t, availability, tt.readErr, tt.polls)

				err := availability.Check(t.Context())
				if (err == nil) != tt.wantReady {
					t.Errorf("Check = %v, want ready: %t", err, tt.wantReady)
				}
				if !tt.wantReady && !errors.Is(err, domain.ErrDeviceUnavailable) {
					t.Errorf("Check = %v, want it to name the cause", err)
				}
				if !availability.Degraded() {
					t.Error("an outage must not count towards a restart")
				}
			})
		})
	}
}

func reportOutage(availability *DeviceAvailability) {
	for range notReadyAfterUnavailablePolls {
		availability.unavailable(domain.ErrDeviceUnavailable)
	}
}

func pollSolarGateway(t *testing.T, availability *DeviceAvailability, readErr error, polls int) {
	t.Helper()
	reader := &mockSolarReader{readErr: readErr}
	svc := NewSolarLoggingService(reader, &mockSolarRepo{}, time.Minute, time.Hour, testLogger()).
		WithAvailability(availability)
	ctx, cancel := context.WithCancel(t.Context())
	go svc.Start(ctx)
	time.Sleep(time.Duration(polls)*time.Minute + time.Second)
	cancel()
	synctest.Wait()
}
