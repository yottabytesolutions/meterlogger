package domain

import (
	"errors"
	"testing"
	"time"
	_ "time/tzdata"
)

func TestDate(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	summerTime := Date{Year: 2026, Month: time.March, Day: 29}
	next := summerTime.AddDays(1)
	if got := next.Start(loc).Sub(summerTime.Start(loc)); got != 23*time.Hour {
		t.Errorf("day on which summer time starts lasts %s, want 23h", got)
	}
	if got := DateOf(next.Start(loc).Add(-time.Second)); got != summerTime {
		t.Errorf("last second belongs to %s, want %s", got, summerTime)
	}
	if !summerTime.Before(next) || next.Before(summerTime) || summerTime.Before(summerTime) {
		t.Error("dates are not ordered")
	}
	if got := (Date{Year: 2026, Month: time.January, Day: 1}).AddDays(-1).String(); got != "2025-12-31" {
		t.Errorf("day before new year = %s", got)
	}
}

func TestNewSolarDay(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	date := Date{Year: 2026, Month: time.October, Day: 25}
	at := func(offset time.Duration) PowerSample { return PowerSample{Time: date.Start(loc).Add(offset), Watt: 1} }
	tests := map[string]struct {
		samples []PowerSample
		wantErr bool
	}{
		"no samples":                    {nil, false},
		"first and last moment":         {[]PowerSample{at(0), at(25*time.Hour - time.Second)}, false},
		"hour that summer time repeats": {[]PowerSample{at(2 * time.Hour), at(3 * time.Hour)}, false},
		"day before":                    {[]PowerSample{at(-time.Second)}, true},
		"day after":                     {[]PowerSample{at(25 * time.Hour)}, true},
		"same moment twice":             {[]PowerSample{at(time.Hour), at(2 * time.Hour), at(time.Hour)}, true},
		"same moment in another zone":   {[]PowerSample{at(time.Hour), {Time: at(time.Hour).Time.UTC()}}, true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			day, dayErr := NewSolarDay(date, loc, 1500, tt.samples)
			if errors.Is(dayErr, ErrSolarDayUnusable) != tt.wantErr {
				t.Fatalf("error = %v, want an unusable day: %t", dayErr, tt.wantErr)
			}
			if !tt.wantErr && (day.Date != date || day.ProductionWh != 1500 || len(day.Samples) != len(tt.samples)) {
				t.Errorf("unexpected day: %+v", day)
			}
		})
	}
}
