package service

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

type fakeHistory struct {
	history domain.SolarHistory
	days    map[domain.Date]float64
	broken  map[domain.Date]bool
	down    bool
	fetched []domain.Date
	tried   map[domain.Date]int
}

func (f *fakeHistory) ReadSolarHistory(context.Context) (domain.SolarHistory, error) {
	if f.down {
		return domain.SolarHistory{}, domain.ErrDeviceUnavailable
	}
	return f.history, nil
}

func (f *fakeHistory) ReadSolarDay(
	_ context.Context, history domain.SolarHistory, date domain.Date,
) (domain.SolarDay, error) {
	f.tried[date]++
	if f.down || f.broken[date] {
		return domain.SolarDay{}, domain.ErrDeviceUnavailable
	}
	f.fetched = append(f.fetched, date)
	return domain.SolarDay{Date: date, Start: date.Start(history.Location), ProductionWh: f.days[date]}, nil
}

type fakeHistoryStore struct {
	days     map[domain.Date]float64
	failures map[domain.Date]domain.SolarCopyFailures
	err      error
}

func (f *fakeHistoryStore) ReadSolarArchive(
	context.Context, string, *time.Location,
) (domain.SolarArchive, error) {
	return domain.SolarArchive{ProductionWh: maps.Clone(f.days), Failures: maps.Clone(f.failures)}, nil
}

func (f *fakeHistoryStore) RecordSolarCopyFailure(_ context.Context, failure domain.SolarCopyFailure) error {
	if f.err != nil {
		return f.err
	}
	date := domain.DateOf(failure.DayStart)
	f.failures[date] = domain.SolarCopyFailures{
		Count: f.failures[date].Count + 1, Last: domain.DateOf(failure.Time.UTC()),
	}
	return nil
}

func (f *fakeHistoryStore) StoreSolarDay(_ context.Context, day domain.SolarDay) error {
	if f.err != nil {
		return f.err
	}
	f.days[day.Date] = day.ProductionWh
	return nil
}

// The synctest clock starts at midnight UTC on 2000-01-01.
func daysAgo(n int) domain.Date {
	return domain.Date{Year: 2000, Month: time.January, Day: 1}.AddDays(-n)
}

func newBackfill(days int) (*fakeHistory, *fakeHistoryStore) {
	source := &fakeHistory{
		history: domain.SolarHistory{Location: time.UTC, First: daysAgo(days)},
		days:    map[domain.Date]float64{},
		broken:  map[domain.Date]bool{},
		tried:   map[domain.Date]int{},
	}
	for n := 1; n <= days; n++ {
		source.days[daysAgo(n)] = 1000
	}
	return source, &fakeHistoryStore{
		days: map[domain.Date]float64{}, failures: map[domain.Date]domain.SolarCopyFailures{},
	}
}

func runBackfill(t *testing.T, source *fakeHistory, store *fakeHistoryStore, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	go NewSolarBackfillService(source, store, testLogger()).Start(ctx)
	time.Sleep(d)
	cancel()
	synctest.Wait()
}

func TestSolarBackfill_CopiesEverythingOnceNewestFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source, store := newBackfill(100)
		runBackfill(t, source, store, time.Minute)
		if !maps.Equal(store.days, source.days) {
			t.Fatalf("stored %d days, want %d", len(store.days), len(source.days))
		}
		if source.fetched[0] != daysAgo(1) || source.fetched[99] != daysAgo(100) {
			t.Errorf("fetched %s to %s, want newest first", source.fetched[0], source.fetched[99])
		}

		source.fetched = nil
		runBackfill(t, source, store, time.Minute)
		if want := []domain.Date{daysAgo(1), daysAgo(2), daysAgo(3)}; !slices.Equal(source.fetched, want) {
			t.Errorf("second run fetched %v, want only the recent days", source.fetched)
		}
	})
}

func TestSolarBackfill_RetriesFailedDayNextNight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source, store := newBackfill(20)
		source.broken[daysAgo(5)] = true
		runBackfill(t, source, store, time.Minute)
		runBackfill(t, source, store, time.Minute)
		if len(store.days) != 19 || source.tried[daysAgo(5)] != 1 {
			t.Fatalf("stored %d days and tried the broken one %d times, want 19 and once a day",
				len(store.days), source.tried[daysAgo(5)])
		}

		source.broken = nil
		runBackfill(t, source, store, 25*time.Hour+time.Minute)
		if _, stored := store.days[daysAgo(5)]; !stored {
			t.Error("the day is not stored after the next night")
		}
	})
}

func TestSolarBackfill_StopsTryingLostDays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const block = 3 * maxConsecutiveErrors
		source, store := newBackfill(100)
		for n := 10; n < 10+block; n++ {
			source.broken[daysAgo(n)] = true
		}
		runBackfill(t, source, store, time.Hour)
		if len(store.days) != 100-block {
			t.Fatalf("stored %d days, want all but the %d broken ones", len(store.days), block)
		}

		runBackfill(t, source, store, 30*24*time.Hour)
		tried := maps.Clone(source.tried)
		runBackfill(t, source, store, 30*24*time.Hour)
		for date := range source.broken {
			if source.tried[date] != tried[date] || tried[date] != store.failures[date].Count {
				t.Errorf("%s tried %d times, then %d times", date, tried[date], source.tried[date])
			}
		}
	})
}

func TestSolarBackfill_ResumesAfterOutage(t *testing.T) {
	outages := map[string]func(source *fakeHistory, store *fakeHistoryStore, down bool){
		"gateway": func(source *fakeHistory, _ *fakeHistoryStore, down bool) { source.down = down },
		"store": func(_ *fakeHistory, store *fakeHistoryStore, down bool) {
			store.err = nil
			if down {
				store.err = errors.New("disk full")
			}
		},
	}
	for name, setOutage := range outages {
		t.Run(name, func(t *testing.T) {
			replaceProcessKiller(t, func() { t.Error("backfill terminated the process") })
			synctest.Test(t, func(t *testing.T) {
				source, store := newBackfill(100)
				setOutage(source, store, true)
				runBackfill(t, source, store, time.Hour)
				if len(store.days) != 0 || len(source.fetched) > 7*maxConsecutiveErrors {
					t.Fatalf("stored %d and fetched %d days during the outage", len(store.days), len(source.fetched))
				}
				setOutage(source, store, false)
				runBackfill(t, source, store, time.Minute)
				if len(store.days) != 100 {
					t.Errorf("stored %d days after the outage, want 100", len(store.days))
				}
			})
		})
	}
}

func TestNextBackfill(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.March, 28, 0, 30, 0, 0, loc)
	if got, want := nextBackfill(now), time.Date(2026, time.March, 29, 1, 0, 0, 0, loc); !got.Equal(want) {
		t.Errorf("next backfill = %s, want %s", got, want)
	}
}
