package domain

import (
	"context"
	"time"
)

// Date is a calendar day in the time zone of a gateway.
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

// DateOf returns the calendar day of t in the location of t.
func DateOf(t time.Time) Date {
	year, month, day := t.Date()
	return Date{year, month, day}
}

// Start returns the first instant of the day in loc.
func (d Date) Start(loc *time.Location) time.Time {
	return time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, loc)
}

// AddDays returns the date n days later, or earlier for a negative n.
func (d Date) AddDays(n int) Date {
	return DateOf(d.Start(time.UTC).AddDate(0, 0, n))
}

// Before reports whether d is earlier than other.
func (d Date) Before(other Date) bool {
	return d.Start(time.UTC).Before(other.Start(time.UTC))
}

func (d Date) String() string {
	return d.Start(time.UTC).Format(time.DateOnly)
}

// PowerSample is the system power at one moment.
type PowerSample struct {
	Time time.Time
	Watt float64
}

// SolarHistory outlines what a gateway remembers. ProductionWh lists the days
// the gateway reports production for. It can lack days that do have data.
type SolarHistory struct {
	GatewaySerial string
	Location      *time.Location
	First         Date
	ProductionWh  map[Date]float64
	LifetimeWh    float64
}

// SolarDay is everything a gateway remembers about one day. The samples do not
// have to add up to ProductionWh: gateways count energy that was produced while
// they could not sample the power.
type SolarDay struct {
	GatewaySerial string
	Date          Date
	Start         time.Time
	ProductionWh  float64
	Samples       []PowerSample
}

// SolarHistoryReader is implemented by gateways that remember past production.
type SolarHistoryReader interface {
	ReadSolarHistory(ctx context.Context) (SolarHistory, error)
	ReadSolarDay(ctx context.Context, history SolarHistory, day Date) (SolarDay, error)
}

// SolarHistoryRepository stores past production per day.
type SolarHistoryRepository interface {
	// CompleteSolarDays returns the production in Wh of every day that is
	// stored completely.
	CompleteSolarDays(ctx context.Context, gatewaySerial string, loc *time.Location) (map[Date]float64, error)
	// StoreSolarDay replaces a day. The day counts as complete only if all of
	// it was stored.
	StoreSolarDay(ctx context.Context, day SolarDay) error
}
