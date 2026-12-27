package domain

import (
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
