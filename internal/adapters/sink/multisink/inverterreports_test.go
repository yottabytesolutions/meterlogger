package multisink_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/multisink"
	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

func inv(serial string, report time.Time) domain.InverterDetails {
	return domain.InverterDetails{SerialNumber: serial, ReportTime: report}
}

// poll stores one snapshot and returns the serials each sink stored for it.
func poll(repo *multisink.SolarRepository, inverters []domain.InverterDetails, sinks ...*mockSolarSink) [][]string {
	for _, s := range sinks {
		s.inverters = []string{}
	}
	_ = repo.StoreSolarData(context.Background(), domain.SolarData{Inverters: inverters})
	stored := make([][]string, len(sinks))
	for i, s := range sinks {
		stored[i] = s.inverters
	}
	return stored
}

func TestSolarRepository_StoresEachInverterReportOnce(t *testing.T) {
	base := time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC)
	t5 := base.Add(5 * time.Minute)
	steps := []struct {
		name string
		in   []domain.InverterDetails
		want []string
	}{
		{"first sight", []domain.InverterDetails{inv("a", base), inv("b", base)}, []string{"a", "b"}},
		{"unchanged reports", []domain.InverterDetails{inv("a", base), inv("b", base)}, []string{}},
		{"one new report", []domain.InverterDetails{inv("a", t5), inv("b", base)}, []string{"a"}},
		{"new inverter", []domain.InverterDetails{inv("a", t5), inv("c", base)}, []string{"c"}},
		{"report time going backwards", []domain.InverterDetails{inv("a", base)}, []string{}},
		{"zero report time", []domain.InverterDetails{inv("z", time.Time{})}, []string{"z"}},
		{"zero report time again", []domain.InverterDetails{inv("z", time.Time{})}, []string{}},
	}

	sink := &mockSolarSink{}
	repo := multisink.NewSolarRepository([]domain.SolarSink{sink}, testLogger())
	for i, step := range steps {
		if got := poll(repo, step.in, sink)[0]; !slices.Equal(got, step.want) {
			t.Errorf("%s: stored %v, want %v", step.name, got, step.want)
		}
		if sink.stored != i+1 {
			t.Errorf("%s: gateway stored %d times, want once per poll", step.name, sink.stored)
		}
	}
}

func TestSolarRepository_FailingSinkCatchesUpAlone(t *testing.T) {
	report := time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC)
	inverters := []domain.InverterDetails{inv("a", report), inv("b", report), inv("c", report)}
	all, none := []string{"a", "b", "c"}, []string{}

	tests := map[string]struct {
		breakSink  func(s *mockSolarSink)
		during     []string
		afterwards []string
	}{
		"gateway row fails": {func(s *mockSolarSink) { s.storeErr = errors.New("down") }, none, all},
		"one inverter fails": {
			func(s *mockSolarSink) { s.brokenInverter = "b" }, []string{"a", "c"}, []string{"b"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			failing, healthy := &mockSolarSink{}, &mockSolarSink{}
			repo := multisink.NewSolarRepository([]domain.SolarSink{failing, healthy}, testLogger())

			tt.breakSink(failing)
			got := poll(repo, inverters, failing, healthy)
			if !slices.Equal(got[0], tt.during) || !slices.Equal(got[1], all) {
				t.Fatalf("first poll stored %v, want %v and %v", got, tt.during, all)
			}

			failing.storeErr, failing.brokenInverter = nil, ""
			got = poll(repo, inverters, failing, healthy)
			if !slices.Equal(got[0], tt.afterwards) || !slices.Equal(got[1], none) {
				t.Errorf("second poll stored %v, want %v and nothing", got, tt.afterwards)
			}
			if got = poll(repo, inverters, failing, healthy); len(got[0])+len(got[1]) != 0 {
				t.Errorf("third poll stored %v, want nothing", got)
			}
		})
	}
}

func TestSolarRepository_ReportsInverterError(t *testing.T) {
	sink := &mockSolarSink{brokenInverter: "b"}
	repo := multisink.NewSolarRepository([]domain.SolarSink{sink}, testLogger())
	err := repo.StoreSolarData(context.Background(), domain.SolarData{
		Inverters: []domain.InverterDetails{inv("a", time.Time{}), inv("b", time.Time{})},
	})
	if !errors.Is(err, errInverter) {
		t.Errorf("error = %v, want %v", err, errInverter)
	}
}
