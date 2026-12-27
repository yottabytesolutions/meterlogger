package multisink_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/multisink"
	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

type mockSolarSink struct {
	storeErr error
	flushErr error
	closeErr error
	stored   int
	flushed  int
	closed   int

	brokenInverter string
	inverters      []string
}

var errInverter = errors.New("inverter rejected")

func (m *mockSolarSink) StoreSolarGateway(_ context.Context, _ domain.SolarData) error {
	m.stored++
	return m.storeErr
}

func (m *mockSolarSink) StoreInverter(
	_ context.Context, _ domain.SolarGateway, inverter domain.InverterDetails,
) error {
	if m.brokenInverter != "" && inverter.SerialNumber == m.brokenInverter {
		return errInverter
	}
	m.inverters = append(m.inverters, inverter.SerialNumber)
	return nil
}

func (m *mockSolarSink) Flush(_ context.Context) error {
	m.flushed++
	return m.flushErr
}

func (m *mockSolarSink) Close() error {
	m.closed++
	return m.closeErr
}

func TestSolarRepository_StoreSolarData_AllSucceed(t *testing.T) {
	s1 := &mockSolarSink{}
	s2 := &mockSolarSink{}
	repo := multisink.NewSolarRepository([]domain.SolarSink{s1, s2}, testLogger())

	data := domain.SolarData{ReadingTime: time.Now()}
	if err := repo.StoreSolarData(context.Background(), data); err != nil {
		t.Errorf("StoreSolarData: %v", err)
	}
	if s1.stored != 1 || s2.stored != 1 {
		t.Errorf("expected both sinks stored once; got s1=%d s2=%d", s1.stored, s2.stored)
	}
}

func TestSolarRepository_StoreSolarData_OneFails(t *testing.T) {
	s1 := &mockSolarSink{storeErr: errors.New("solar error")}
	s2 := &mockSolarSink{}
	repo := multisink.NewSolarRepository([]domain.SolarSink{s1, s2}, testLogger())

	err := repo.StoreSolarData(context.Background(), domain.SolarData{})
	if err == nil {
		t.Error("expected error, got nil")
	}
	if s2.stored != 1 {
		t.Errorf("s2 should have been called; stored=%d", s2.stored)
	}
}

func TestSolarRepository_Flush(t *testing.T) {
	s1 := &mockSolarSink{}
	s2 := &mockSolarSink{}
	repo := multisink.NewSolarRepository([]domain.SolarSink{s1, s2}, testLogger())
	if err := repo.Flush(context.Background()); err != nil {
		t.Errorf("Flush: %v", err)
	}
	if s1.flushed != 1 || s2.flushed != 1 {
		t.Errorf("expected both sinks flushed once; got s1=%d s2=%d", s1.flushed, s2.flushed)
	}
}

func TestSolarRepository_Close(t *testing.T) {
	s1 := &mockSolarSink{}
	s2 := &mockSolarSink{}
	repo := multisink.NewSolarRepository([]domain.SolarSink{s1, s2}, testLogger())
	if err := repo.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if s1.closed != 1 || s2.closed != 1 {
		t.Errorf("expected both sinks closed once; got s1=%d s2=%d", s1.closed, s2.closed)
	}
}

func TestSolarRepository_Panic_EmptySinks(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic for empty sinks")
		}
	}()
	multisink.NewSolarRepository([]domain.SolarSink{}, testLogger())
}
