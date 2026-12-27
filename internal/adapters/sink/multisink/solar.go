//nolint:dupl // solar shares the fan-out shape with heat and grid but operates on a distinct domain type
package multisink

import (
	"context"
	"log/slog"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

// SolarRepository fans out to multiple domain.SolarRepository implementations.
type SolarRepository struct {
	sinks  []domain.SolarRepository
	logger *slog.Logger
}

// NewSolarRepository wraps the given sinks. Panics if sinks is empty.
func NewSolarRepository(sinks []domain.SolarRepository, logger *slog.Logger) *SolarRepository {
	if len(sinks) == 0 {
		panic("multisink.SolarRepository: at least one sink required")
	}
	return &SolarRepository{sinks: sinks, logger: logger}
}

// StoreSolarData writes to all sinks concurrently and returns a combined error.
func (r *SolarRepository) StoreSolarData(ctx context.Context, d domain.SolarData) error {
	return fanOut(ctx, r.sinks, r.logger, "multisink: solar store",
		func(ctx context.Context, s domain.SolarRepository) error {
			return s.StoreSolarData(ctx, d)
		})
}

// Flush flushes all sinks concurrently and returns a combined error.
func (r *SolarRepository) Flush(ctx context.Context) error {
	return fanOut(ctx, r.sinks, r.logger, "multisink: solar flush",
		func(ctx context.Context, s domain.SolarRepository) error {
			return s.Flush(ctx)
		})
}

// Close closes all sinks concurrently and returns a combined error.
func (r *SolarRepository) Close() error {
	return fanOutClose(r.sinks, r.logger, "multisink: solar close",
		func(s domain.SolarRepository) error {
			return s.Close()
		})
}
