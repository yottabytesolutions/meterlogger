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

	run := backfillRun{source: s.source, store: s.store, logger: s.logger, history: history}
	err = run.copyDays(ctx, due)
	s.logger.InfoContext(ctx, "solar backfill stopped",
		slog.Int("days_copied", run.copied),
		slog.Int("days_failed", run.failed),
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
