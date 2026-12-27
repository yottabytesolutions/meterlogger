package domain

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Date is a calendar day in the time zone of a gateway.
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

func DateOf(t time.Time) Date {
	year, month, day := t.Date()
	return Date{year, month, day}
}

func (d Date) Start(loc *time.Location) time.Time {
	return time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, loc)
}

// AddDays accepts a negative n.
func (d Date) AddDays(n int) Date {
	return DateOf(d.Start(time.UTC).AddDate(0, 0, n))
}

func (d Date) Before(other Date) bool {
	return d.Start(time.UTC).Before(other.Start(time.UTC))
}

func (d Date) String() string {
	return d.Start(time.UTC).Format(time.DateOnly)
}

// ErrSolarDayUnusable marks what a gateway answered for one day as unusable. It
// counts against that day only. Every other error says nothing about the day.
var ErrSolarDayUnusable = errors.New("unusable solar day")

type PowerSample struct {
	Time time.Time
	Watt float64
}

// SolarHistory outlines what a gateway remembers. Its days are calendar days
// in Location.
type SolarHistory struct {
	GatewaySerial string
	Location      *time.Location
	First         Date
	LifetimeWh    float64
}

// SolarDay is everything a gateway remembers about one day. The samples do not
// have to add up to ProductionWh: gateways count energy that was produced while
// they could not sample the power.
type SolarDay struct {
	Date         Date
	ProductionWh float64
	Samples      []PowerSample
}

// NewSolarDay rejects samples outside the day in loc and samples that share a
// timestamp, so that a repository can count the samples of a day to tell
// whether it holds all of them.
func NewSolarDay(date Date, loc *time.Location, productionWh float64, samples []PowerSample) (SolarDay, error) {
	seen := make(map[int64]struct{}, len(samples))
	for _, sample := range samples {
		if DateOf(sample.Time.In(loc)) != date {
			return SolarDay{}, fmt.Errorf("%w: sample of %s does not belong to %s",
				ErrSolarDayUnusable, sample.Time.In(loc), date)
		}
		if _, duplicate := seen[sample.Time.UnixNano()]; duplicate {
			return SolarDay{}, fmt.Errorf("%w: %s has two samples of %s",
				ErrSolarDayUnusable, date, sample.Time.In(loc))
		}
		seen[sample.Time.UnixNano()] = struct{}{}
	}
	return SolarDay{Date: date, ProductionWh: productionWh, Samples: samples}, nil
}

// SolarCopyFailure is one failed attempt to copy a day.
type SolarCopyFailure struct {
	Date   Date
	Time   time.Time
	Reason string
}

// SolarHistoryReader is implemented by gateways that remember past production.
// ReadSolarDay returns a day without samples only if the gateway has no data
// for it. Any doubt about that is an ErrSolarDayUnusable.
type SolarHistoryReader interface {
	ReadSolarHistory(ctx context.Context) (SolarHistory, error)
	ReadSolarDay(ctx context.Context, date Date, loc *time.Location) (SolarDay, error)
}

// SolarHistoryRepository stores past production per gateway and per calendar
// day in loc.
type SolarHistoryRepository interface {
	// PrepareSolarArchive can be repeated.
	PrepareSolarArchive(ctx context.Context) error
	ReadSolarArchive(ctx context.Context, gatewaySerial string, loc *time.Location) (SolarArchive, error)
	// StoreSolarDay stores the day again if it is there already. The day counts
	// as complete only if all of it was stored.
	StoreSolarDay(ctx context.Context, gatewaySerial string, loc *time.Location, day SolarDay) error
	RecordSolarCopyFailure(
		ctx context.Context, gatewaySerial string, loc *time.Location, failure SolarCopyFailure,
	) error
}
