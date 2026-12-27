package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const (
	backfillHour       = 1
	backfillRetryDelay = 10 * time.Minute
)

// SolarBackfillService copies the days a gateway remembers to a repository. The
// archive in the repository is the only record of progress and decides which
// days are due, so a run can stop at any point and the next one continues.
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
	archive, err := s.store.ReadSolarArchive(ctx, history.GatewaySerial, history.Location)
	if err != nil {
		return nil, fmt.Errorf("read solar archive: %w", err)
	}
	due := archive.DaysToCopy(history.First, domain.DateOf(time.Now().In(history.Location)))
	s.logger.InfoContext(ctx, "solar backfill started",
		slog.String("first_day", history.First.String()),
		slog.Int("days_to_copy", len(due)),
		slog.Int("days_lost", archive.LostDays()),
		slog.Float64("stored_wh", archive.TotalWh()),
		slog.Float64("gateway_lifetime_wh", history.LifetimeWh),
	)

	failed, err := s.copyDays(ctx, history, due)
	if err != nil {
		return nil, err
	}
	s.logger.InfoContext(ctx, "solar backfill finished",
		slog.Int("days_copied", len(due)-failed), slog.Int("days_failed", failed))
	return history.Location, nil
}

// copyDays skips a day that fails, so that it cannot block the others. It gives
// up after several failures in a row, which mean that the gateway or the
// repository is unavailable.
func (s *SolarBackfillService) copyDays(
	ctx context.Context, history domain.SolarHistory, days []domain.Date,
) (int, error) {
	failed, consecutive := 0, 0
	for _, date := range days {
		err := s.copyDay(ctx, history, date)
		if err == nil {
			consecutive = 0
			continue
		}
		if ctx.Err() != nil {
			return failed, err
		}
		s.logger.WarnContext(ctx, "solar backfill skipped a day",
			slog.String("day", date.String()), slog.Any("error", err))
		if recordErr := s.recordFailure(ctx, history, date, err); recordErr != nil {
			return failed, errors.Join(err, recordErr)
		}
		failed++
		consecutive++
		if consecutive == maxConsecutiveErrors {
			return failed, err
		}
	}
	return failed, nil
}

func (s *SolarBackfillService) copyDay(ctx context.Context, history domain.SolarHistory, date domain.Date) error {
	day, err := s.source.ReadSolarDay(ctx, history, date)
	if err != nil {
		return fmt.Errorf("read %s: %w", date, err)
	}
	err = withStoreTimeout(ctx, func(ctx context.Context) error { return s.store.StoreSolarDay(ctx, day) })
	if err != nil {
		return fmt.Errorf("store %s: %w", date, err)
	}
	return nil
}

func (s *SolarBackfillService) recordFailure(
	ctx context.Context, history domain.SolarHistory, date domain.Date, cause error,
) error {
	failure := domain.SolarCopyFailure{
		GatewaySerial: history.GatewaySerial,
		DayStart:      date.Start(history.Location),
		Time:          time.Now(),
		Reason:        cause.Error(),
	}
	err := withStoreTimeout(ctx, func(ctx context.Context) error {
		return s.store.RecordSolarCopyFailure(ctx, failure)
	})
	if err != nil {
		return fmt.Errorf("record failure of %s: %w", date, err)
	}
	return nil
}
