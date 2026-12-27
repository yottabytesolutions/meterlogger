package domain

import (
	"slices"
	"testing"
	"time"
)

func TestSolarArchive_DaysToCopy(t *testing.T) {
	today := Date{Year: 2026, Month: time.March, Day: 30}
	ago := func(n int) Date { return today.AddDays(-n) }
	recent := []Date{ago(1), ago(2), ago(3)}

	tests := map[string]struct {
		change func(a SolarArchive)
		want   []Date
	}{
		"everything stored": {func(SolarArchive) {}, recent},
		"day not stored": {
			func(a SolarArchive) { delete(a.ProductionWh, ago(6)) },
			append(slices.Clone(recent), ago(6)),
		},
		"stored day without data": {func(a SolarArchive) { a.ProductionWh[ago(6)] = 0 }, recent},
		"failed before today": {func(a SolarArchive) {
			delete(a.ProductionWh, ago(6))
			a.Failures[ago(6)] = SolarCopyFailures{Count: maxSolarCopyFailures - 1, Last: ago(1)}
		}, append(slices.Clone(recent), ago(6))},
		"failed today": {func(a SolarArchive) {
			delete(a.ProductionWh, ago(6))
			a.Failures[ago(6)] = SolarCopyFailures{Count: 1, Last: today}
		}, recent},
		"lost": {func(a SolarArchive) {
			delete(a.ProductionWh, ago(6))
			a.Failures[ago(6)] = SolarCopyFailures{Count: maxSolarCopyFailures, Last: ago(20)}
		}, recent},
		"refresh failed today": {func(a SolarArchive) {
			a.Failures[ago(2)] = SolarCopyFailures{Count: 1, Last: today}
		}, []Date{ago(1), ago(3)}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			archive := SolarArchive{ProductionWh: map[Date]float64{}, Failures: map[Date]SolarCopyFailures{}}
			for n := 1; n <= 10; n++ {
				archive.ProductionWh[ago(n)] = 1000
			}
			tt.change(archive)
			if got := archive.DaysToCopy(ago(10), today); !slices.Equal(got, tt.want) {
				t.Errorf("days to copy = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSolarArchive_Totals(t *testing.T) {
	day := Date{Year: 2026, Month: time.March, Day: 1}
	archive := SolarArchive{
		ProductionWh: map[Date]float64{day: 1000, day.AddDays(1): 500},
		Failures: map[Date]SolarCopyFailures{
			day:            {Count: maxSolarCopyFailures},
			day.AddDays(2): {Count: maxSolarCopyFailures},
			day.AddDays(3): {Count: 1},
		},
	}
	if got := archive.LostDays(); got != 1 {
		t.Errorf("lost days = %d, want only the one that is not stored", got)
	}
	if got := archive.TotalWh(); got != 1500 {
		t.Errorf("total = %v Wh, want 1500", got)
	}
}
