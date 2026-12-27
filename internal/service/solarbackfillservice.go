package service

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const (
	backfillHour       = 1
	backfillRetryDelay = 10 * time.Minute

	// refreshedDays are fetched again on every run, since a gateway can still
	// complete them after midnight.
	refreshedDays = 3

	// productionToleranceWh absorbs the rounding of gateways to 0.01 kWh.
	productionToleranceWh = 15
)

// SolarBackfillService copies the days a gateway remembers and the repository
// lacks. The repository is the only record of progress, so a run can stop at
// any point and the next one continues.
type SolarBackfillService struct {
	source domain.SolarHistoryReader
	store  domain.SolarHistoryRepository
	logger *slog.Logger
}

// NewSolarBackfillService creates a backfill from source to store.
func NewSolarBackfillService(
	source domain.SolarHistoryReader, store domain.SolarHistoryRepository, logger *slog.Logger,
) *SolarBackfillService {
	return &SolarBackfillService{source: source, store: store, logger: logger}
}

// Start runs the backfill immediately and then every night.
func (s *SolarBackfillService) Start(ctx context.Context) {
	for {
		next := time.Now().Add(backfillRetryDelay)
		loc, err := s.run(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.logger.WarnContext(ctx, "solar backfill interrupted; retrying later", slog.Any("error", err))
		} else {
			next = nextBackfill(time.Now().In(loc))
		}
		select {
		case <-time.After(time.Until(next)):
		case <-ctx.Done():
			return
		}
	}
}

func nextBackfill(now time.Time) time.Time {
	return domain.DateOf(now).AddDays(1).Start(now.Location()).Add(backfillHour * time.Hour)
}

func (s *SolarBackfillService) run(ctx context.Context) (*time.Location, error) {
	history, err := s.source.ReadSolarHistory(ctx)
	if err != nil {
		return nil, fmt.Errorf("read solar history: %w", err)
	}
	complete, err := s.store.CompleteSolarDays(ctx, history.GatewaySerial, history.Location)
	if err != nil {
		return nil, fmt.Errorf("list stored solar days: %w", err)
	}
	today := domain.DateOf(time.Now().In(history.Location))
	missing := missingDays(history, complete, today)
	s.logger.InfoContext(ctx, "solar backfill started",
		slog.String("first_day", history.First.String()), slog.Int("days_to_fetch", len(missing)))

	failed, err := s.copyDays(ctx, history, missing, complete)
	if err != nil {
		return nil, err
	}
	s.logger.InfoContext(ctx, "solar backfill finished",
		slog.Int("days_copied", len(missing)-failed),
		slog.Int("days_failed", failed),
		slog.Float64("stored_wh", total(complete)+history.ProductionWh[today]),
		slog.Float64("gateway_lifetime_wh", history.LifetimeWh),
	)
	return history.Location, nil
}

// copyDays skips a day that fails, so that it cannot block the others. It gives
// up after several failures in a row, which mean that the gateway or the
// repository is unavailable.
func (s *SolarBackfillService) copyDays(
	ctx context.Context, history domain.SolarHistory, days []domain.Date, complete map[domain.Date]float64,
) (int, error) {
	failed, consecutive := 0, 0
	for _, date := range days {
		productionWh, err := s.copyDay(ctx, history, date)
		if err == nil {
			complete[date] = productionWh
			consecutive = 0
			continue
		}
		failed++
		consecutive++
		if ctx.Err() != nil || consecutive == maxConsecutiveErrors {
			return failed, err
		}
		s.logger.WarnContext(ctx, "solar backfill skipped a day",
			slog.String("day", date.String()), slog.Any("error", err))
	}
	return failed, nil
}

func (s *SolarBackfillService) copyDay(
	ctx context.Context, history domain.SolarHistory, date domain.Date,
) (float64, error) {
	day, err := s.source.ReadSolarDay(ctx, history, date)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", date, err)
	}
	if expected := history.ProductionWh[date]; day.ProductionWh == 0 && expected > 0 {
		return 0, fmt.Errorf("gateway returned no data for %s, but reports %.0f Wh", date, expected)
	}
	err = withStoreTimeout(ctx, func(ctx context.Context) error { return s.store.StoreSolarDay(ctx, day) })
	if err != nil {
		return 0, fmt.Errorf("store %s: %w", date, err)
	}
	return day.ProductionWh, nil
}

// missingDays returns the finished days to fetch, the most recent one first.
func missingDays(history domain.SolarHistory, complete map[domain.Date]float64, today domain.Date) []domain.Date {
	var missing []domain.Date
	refreshFrom := today.AddDays(-refreshedDays)
	for date := today.AddDays(-1); !date.Before(history.First); date = date.AddDays(-1) {
		stored, isStored := complete[date]
		expected, isListed := history.ProductionWh[date]
		differs := isListed && math.Abs(stored-expected) > productionToleranceWh
		if !isStored || differs || !date.Before(refreshFrom) {
			missing = append(missing, date)
		}
	}
	return missing
}

func total(production map[domain.Date]float64) float64 {
	sum := 0.0
	for _, wh := range production {
		sum += wh
	}
	return sum
}
