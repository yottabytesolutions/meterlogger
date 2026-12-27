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
	maxUnreadDays      = 5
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

// Start runs the backfill immediately and then every night. Only a run that
// found the gateway unavailable is repeated sooner.
func (s *SolarBackfillService) Start(ctx context.Context) {
	loc := time.Local
	for {
		history, err := s.run(ctx)
		if ctx.Err() != nil {
			return
		}
		if history.Location != nil {
			loc = history.Location
		}
		next := nextBackfill(time.Now().In(loc))
		switch {
		case errors.Is(err, domain.ErrDeviceUnavailable):
			next = time.Now().Add(backfillRetryDelay)
			s.logger.WarnContext(ctx, "solar backfill interrupted; gateway unavailable", slog.Any("error", err))
		case err != nil:
			s.logger.ErrorContext(ctx, "solar backfill failed", slog.Any("error", err))
		}
		s.logger.InfoContext(ctx, "next solar backfill scheduled", slog.Time("at", next))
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

func (s *SolarBackfillService) run(ctx context.Context) (domain.SolarHistory, error) {
	history, err := s.source.ReadSolarHistory(ctx)
	if err != nil {
		return domain.SolarHistory{}, fmt.Errorf("read solar history: %w", err)
	}
	archive, err := s.readArchive(ctx, history)
	if err != nil {
		return history, err
	}
	due := archive.DaysToCopy(history.First, domain.DateOf(time.Now().In(history.Location)))
	s.logger.InfoContext(ctx, "solar backfill started",
		slog.String("first_day", history.First.String()),
		slog.Int("days_to_copy", len(due)),
		slog.Int("days_lost", archive.LostDays()),
		slog.Float64("stored_wh", archive.TotalWh()),
		slog.Float64("gateway_lifetime_wh", history.LifetimeWh),
	)

	run, err := s.copyDays(ctx, history, due)
	s.logger.InfoContext(ctx, "solar backfill stopped",
		slog.Int("days_copied", run.copied),
		slog.Int("days_unusable", run.unusable),
		slog.Int("days_unread", len(run.unread)),
		slog.Bool("finished", err == nil))
	return history, err
}

func (s *SolarBackfillService) readArchive(
	ctx context.Context, history domain.SolarHistory,
) (domain.SolarArchive, error) {
	if err := withStoreTimeout(ctx, s.store.PrepareSolarArchive); err != nil {
		return domain.SolarArchive{}, fmt.Errorf("prepare solar archive: %w", err)
	}
	archive, err := s.store.ReadSolarArchive(ctx, history.GatewaySerial, history.Location)
	if err != nil {
		return domain.SolarArchive{}, fmt.Errorf("read solar archive: %w", err)
	}
	return archive, nil
}

// backfillRun tells what happened to the days of one run.
type backfillRun struct {
	copied, unusable int
	lastCopied       domain.Date
	unread           []unreadDay
}

type unreadDay struct {
	date  domain.Date
	cause error
}

// copyDays lets no single day block the others. An unusable day is recorded
// against that day. The days the gateway did not answer for are settled a few
// at a time. Any other error ends the run.
func (s *SolarBackfillService) copyDays(
	ctx context.Context, history domain.SolarHistory, days []domain.Date,
) (backfillRun, error) {
	var run backfillRun
	for _, date := range days {
		if err := s.tryDay(ctx, history, date, &run); err != nil {
			return run, err
		}
		if len(run.unread) == maxUnreadDays {
			if err := s.settleUnreadDays(ctx, history, &run); err != nil {
				return run, err
			}
		}
	}
	return run, s.settleUnreadDays(ctx, history, &run)
}

func (s *SolarBackfillService) tryDay(
	ctx context.Context, history domain.SolarHistory, date domain.Date, run *backfillRun,
) error {
	err := s.copyDay(ctx, history, date)
	switch {
	case err == nil:
		run.copied++
		run.lastCopied = date
	case errors.Is(err, domain.ErrSolarDayUnusable):
		run.unusable++
		return s.recordFailure(ctx, history, date, err)
	case errors.Is(err, domain.ErrDeviceUnavailable):
		run.unread = append(run.unread, unreadDay{date, err})
		s.logger.WarnContext(ctx, "solar backfill could not read a day",
			slog.String("day", date.String()), slog.Any("error", err))
	default:
		return err
	}
	return nil
}

// settleUnreadDays tries the unread days again and then finds out whether the
// gateway or the days are at fault. If the gateway still answers for a day it
// answered for before, the days that remain unread are recorded as failures.
// Otherwise nothing counts against them and the next run comes soon.
func (s *SolarBackfillService) settleUnreadDays(
	ctx context.Context, history domain.SolarHistory, run *backfillRun,
) error {
	if len(run.unread) == 0 {
		return nil
	}
	unavailable := fmt.Errorf("%d days not read: %w", len(run.unread), domain.ErrDeviceUnavailable)
	if run.copied == 0 {
		return unavailable
	}
	answered := run.lastCopied

	retry := run.unread
	run.unread = nil
	for _, day := range retry {
		if err := s.tryDay(ctx, history, day.date, run); err != nil {
			return err
		}
	}
	if len(run.unread) == 0 {
		return nil
	}
	if _, err := s.source.ReadSolarDay(ctx, answered, history.Location); err != nil {
		return fmt.Errorf("%w: %w", unavailable, err)
	}
	for _, day := range run.unread {
		if err := s.recordFailure(ctx, history, day.date, day.cause); err != nil {
			return err
		}
	}
	run.unusable += len(run.unread)
	run.unread = nil
	return nil
}

func (s *SolarBackfillService) copyDay(ctx context.Context, history domain.SolarHistory, date domain.Date) error {
	day, err := s.source.ReadSolarDay(ctx, date, history.Location)
	if err != nil {
		return fmt.Errorf("read %s: %w", date, err)
	}
	err = withStoreTimeout(ctx, func(ctx context.Context) error {
		return s.store.StoreSolarDay(ctx, history.GatewaySerial, history.Location, day)
	})
	if err != nil {
		return fmt.Errorf("store %s: %w", date, err)
	}
	return nil
}

func (s *SolarBackfillService) recordFailure(
	ctx context.Context, history domain.SolarHistory, date domain.Date, cause error,
) error {
	s.logger.WarnContext(ctx, "solar backfill skipped a day",
		slog.String("day", date.String()), slog.Any("error", cause))
	failure := domain.SolarCopyFailure{Date: date, Time: time.Now(), Reason: cause.Error()}
	err := withStoreTimeout(ctx, func(ctx context.Context) error {
		return s.store.RecordSolarCopyFailure(ctx, history.GatewaySerial, history.Location, failure)
	})
	if err != nil {
		return fmt.Errorf("record failure of %s: %w", date, err)
	}
	return nil
}
