package service

import (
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

func (m *mockSolarRepo) snapshots() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.stored)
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
		if snapshots := repo.snapshots(); snapshots != 0 {
			t.Fatalf("stored %d snapshots during the outage, want none", snapshots)
		}

		reader.set(domain.SolarData{}, nil)
		time.Sleep(10 * time.Minute)
		if snapshots := repo.snapshots(); snapshots != 10 {
			t.Errorf("stored %d snapshots, want 10", snapshots)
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
