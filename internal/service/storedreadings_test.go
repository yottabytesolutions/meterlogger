package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const testGateway = "env1"

func inv(serial string, report time.Time) domain.InverterDetails {
	return domain.InverterDetails{SerialNumber: serial, ReportTime: report}
}

// TestSolarLoggingService_SkipsStoredReports checks the wiring: across two
// polls of an unchanged reading, the aggregate is stored twice but each
// inverter only once.
func TestSolarLoggingService_SkipsStoredReports(t *testing.T) {
	report := time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC)
	data := domain.SolarData{
		Watt: 300, Gateway: domain.SolarGateway{Serial: testGateway},
		Inverters: []domain.InverterDetails{inv("a", report), inv("b", report)},
	}
	reader := &mockSolarReader{data: data}
	repo := &mockSolarRepo{}
	svc := NewSolarLoggingService(reader, repo, time.Hour, time.Hour, testLogger())

	for range 2 {
		if err := svc.runReadAndStore(context.Background()); err != nil {
			t.Fatalf("runReadAndStore: %v", err)
		}
	}

	if len(repo.stored) != 2 {
		t.Fatalf("stored snapshots = %d, want 2", len(repo.stored))
	}
	if got := len(repo.stored[0].Inverters); got != 2 {
		t.Errorf("first poll inverter rows = %d, want 2", got)
	}
	if got := len(repo.stored[1].Inverters); got != 0 {
		t.Errorf("second poll inverter rows = %d, want 0 (already stored)", got)
	}
}

func TestSolarLoggingService_RetriesInvertersAfterFailedStore(t *testing.T) {
	report := time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC)
	reader := &mockSolarReader{data: domain.SolarData{Inverters: []domain.InverterDetails{inv("a", report)}}}
	repo := &mockSolarRepo{storeErr: errors.New("database down")}
	svc := NewSolarLoggingService(reader, repo, time.Hour, time.Hour, testLogger())

	if err := svc.runReadAndStore(context.Background()); err == nil {
		t.Fatal("runReadAndStore: want the store error")
	}
	repo.storeErr = nil
	for range 2 {
		if err := svc.runReadAndStore(context.Background()); err != nil {
			t.Fatalf("runReadAndStore: %v", err)
		}
	}

	for i, want := range []int{1, 1, 0} {
		if got := len(repo.stored[i].Inverters); got != want {
			t.Errorf("poll %d passed %d inverter rows to the sink, want %d", i, got, want)
		}
	}
}
