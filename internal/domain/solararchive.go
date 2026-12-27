package domain

const (
	// refreshedSolarDays are copied again although they are stored, since a
	// gateway can still complete them after midnight.
	refreshedSolarDays = 3

	// maxSolarCopyFailures is the number of failed attempts, at most one per
	// calendar day, after which a day is considered lost.
	maxSolarCopyFailures = 7
)

// SolarArchive is what a repository holds of the history of a gateway.
type SolarArchive struct {
	// ProductionWh has every completely stored day, including the days for
	// which the gateway has no data.
	ProductionWh map[Date]float64
	Failures     map[Date]SolarCopyFailures
}

// SolarCopyFailures summarizes the failed attempts to copy one day.
type SolarCopyFailures struct {
	Count int
	Last  Date
}

// DaysToCopy returns the finished days since first that are due, the most
// recent one first.
func (a SolarArchive) DaysToCopy(first, today Date) []Date {
	var due []Date
	for date := today.AddDays(-1); !date.Before(first); date = date.AddDays(-1) {
		_, stored := a.ProductionWh[date]
		settled := stored && date.Before(today.AddDays(-refreshedSolarDays))
		failures := a.Failures[date]
		attemptedToday := failures.Count > 0 && failures.Last == today
		if !settled && !attemptedToday && !a.lost(date) {
			due = append(due, date)
		}
	}
	return due
}

// LostDays returns the number of days that are not copied anymore because every
// attempt failed.
func (a SolarArchive) LostDays() int {
	lost := 0
	for date := range a.Failures {
		if a.lost(date) {
			lost++
		}
	}
	return lost
}

// TotalWh returns the production of all stored days.
func (a SolarArchive) TotalWh() float64 {
	total := 0.0
	for _, wh := range a.ProductionWh {
		total += wh
	}
	return total
}

func (a SolarArchive) lost(date Date) bool {
	_, stored := a.ProductionWh[date]
	return !stored && a.Failures[date].Count >= maxSolarCopyFailures
}
