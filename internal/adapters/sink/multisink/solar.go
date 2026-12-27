package multisink

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

// SolarRepository implements domain.SolarRepository on top of several sinks. It
// tracks per sink which inverter reports are stored, so a failing sink catches
// up on the next poll without the others storing the same rows again.
type SolarRepository struct {
	sinks  []solarSink
	logger *slog.Logger
}

type solarSink struct {
	domain.SolarSink

	reports inverterReports
}

// NewSolarRepository wraps the given sinks. Panics if sinks is empty.
func NewSolarRepository(sinks []domain.SolarSink, logger *slog.Logger) *SolarRepository {
	if len(sinks) == 0 {
		panic("multisink.SolarRepository: at least one sink required")
	}
	r := &SolarRepository{logger: logger}
	for _, sink := range sinks {
		r.sinks = append(r.sinks, solarSink{sink, inverterReports{}})
	}
	return r
}

// StoreSolarData writes to all sinks concurrently and returns a combined error.
func (r *SolarRepository) StoreSolarData(ctx context.Context, d domain.SolarData) error {
	return fanOut(ctx, r.sinks, r.logger, "multisink: solar store",
		func(ctx context.Context, s solarSink) error {
			return s.store(ctx, d)
		})
}

func (s solarSink) store(ctx context.Context, d domain.SolarData) error {
	if err := s.StoreSolarGateway(ctx, d); err != nil {
		return err
	}
	var errs []error
	for _, inverter := range d.Inverters {
		if !s.reports.isNew(inverter) {
			continue
		}
		if err := s.StoreInverter(ctx, d.Gateway, inverter); err != nil {
			errs = append(errs, fmt.Errorf("inverter %s: %w", inverter.SerialNumber, err))
			continue
		}
		s.reports.markStored(inverter)
	}
	return errors.Join(errs...)
}

// Flush flushes all sinks concurrently and returns a combined error.
func (r *SolarRepository) Flush(ctx context.Context) error {
	return fanOut(ctx, r.sinks, r.logger, "multisink: solar flush",
		func(ctx context.Context, s solarSink) error {
			return s.Flush(ctx)
		})
}

// Close closes all sinks concurrently and returns a combined error.
func (r *SolarRepository) Close() error {
	return fanOutClose(r.sinks, r.logger, "multisink: solar close",
		func(s solarSink) error {
			return s.Close()
		})
}
