package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const maxUnreadDays = 5

// backfillRun copies the due days of one gateway once and keeps the score.
type backfillRun struct {
	source  domain.SolarHistoryReader
	store   domain.SolarHistoryRepository
	logger  *slog.Logger
	history domain.SolarHistory

	copied, failed int
	lastCopied     domain.Date
	unread         []unreadDay
}

type unreadDay struct {
	date  domain.Date
	cause error
}

// copyDays lets no single day block the others. An unusable day is recorded
// against that day. The days the gateway did not answer for are settled a few
// at a time. Any other error ends the run.
func (r *backfillRun) copyDays(ctx context.Context, days []domain.Date) error {
	for _, date := range days {
		if err := r.tryDay(ctx, date); err != nil {
			return err
		}
		if len(r.unread) < maxUnreadDays {
			continue
		}
		if err := r.settleUnreadDays(ctx); err != nil {
			return err
		}
	}
	return r.settleUnreadDays(ctx)
}

func (r *backfillRun) tryDay(ctx context.Context, date domain.Date) error {
	err := r.copyDay(ctx, date)
	switch {
	case err == nil:
		r.copied++
		r.lastCopied = date
		return nil
	case errors.Is(err, domain.ErrSolarDayUnusable):
		return r.recordFailure(ctx, date, err)
	case errors.Is(err, domain.ErrDeviceUnavailable):
		r.unread = append(r.unread, unreadDay{date, err})
		r.logger.WarnContext(ctx, "solar backfill could not read a day",
			slog.String("day", date.String()), slog.Any("error", err))
		return nil
	default:
		return err
	}
}

// settleUnreadDays finds out whether the gateway or the unread days are at
// fault. It reads them once more. If some stay unread while the gateway still
// answers for a day it answered for before, those days get a failed attempt.
// Without such a day to compare with, or without its answer, the gateway
// counts as unavailable: nothing is held against the days.
func (r *backfillRun) settleUnreadDays(ctx context.Context) error {
	if len(r.unread) == 0 {
		return nil
	}
	if r.copied == 0 {
		return r.gatewayUnavailable(nil) // no day to compare with
	}
	answered := r.lastCopied
	if err := r.retryUnreadDays(ctx); err != nil || len(r.unread) == 0 {
		return err
	}
	if _, err := r.source.ReadSolarDay(ctx, answered, r.history.Location); err != nil {
		return r.gatewayUnavailable(err)
	}
	return r.failUnreadDays(ctx)
}

func (r *backfillRun) retryUnreadDays(ctx context.Context) error {
	retry := r.unread
	r.unread = nil
	for _, day := range retry {
		if err := r.tryDay(ctx, day.date); err != nil {
			return err
		}
	}
	return nil
}

func (r *backfillRun) failUnreadDays(ctx context.Context) error {
	failing := r.unread
	r.unread = nil
	for _, day := range failing {
		if err := r.recordFailure(ctx, day.date, day.cause); err != nil {
			return err
		}
	}
	return nil
}

func (r *backfillRun) gatewayUnavailable(cause error) error {
	err := fmt.Errorf("%d days not read: %w", len(r.unread), domain.ErrDeviceUnavailable)
	if cause == nil {
		return err
	}
	return fmt.Errorf("%w: %w", err, cause)
}

func (r *backfillRun) copyDay(ctx context.Context, date domain.Date) error {
	day, err := r.source.ReadSolarDay(ctx, date, r.history.Location)
	if err != nil {
		return fmt.Errorf("read %s: %w", date, err)
	}
	err = withStoreTimeout(ctx, func(ctx context.Context) error {
		return r.store.StoreSolarDay(ctx, r.history.GatewaySerial, r.history.Location, day)
	})
	if err != nil {
		return fmt.Errorf("store %s: %w", date, err)
	}
	return nil
}

func (r *backfillRun) recordFailure(ctx context.Context, date domain.Date, cause error) error {
	r.failed++
	r.logger.WarnContext(ctx, "solar backfill skipped a day",
		slog.String("day", date.String()), slog.Any("error", cause))
	failure := domain.SolarCopyFailure{Date: date, Time: time.Now(), Reason: cause.Error()}
	err := withStoreTimeout(ctx, func(ctx context.Context) error {
		return r.store.RecordSolarCopyFailure(ctx, r.history.GatewaySerial, r.history.Location, failure)
	})
	if err != nil {
		return fmt.Errorf("record failure of %s: %w", date, err)
	}
	return nil
}
