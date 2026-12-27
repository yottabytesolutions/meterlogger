package service

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

type fakeHistory struct {
	history  domain.SolarHistory
	days     map[domain.Date]float64
	unusable map[domain.Date]bool
	down     bool
	daysDown bool
	// downAfter is the number of answered days after which the gateway goes down.
	downAfter int
	dropped   map[domain.Date]int
	failure   error
	fetched   []domain.Date
	tried     map[domain.Date]int

	mu   sync.Mutex
	runs int
}

func (f *fakeHistory) runCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs
}

func (f *fakeHistory) ReadSolarHistory(context.Context) (domain.SolarHistory, error) {
	f.mu.Lock()
	f.runs++
	f.mu.Unlock()
	if f.down {
		return domain.SolarHistory{}, domain.ErrDeviceUnavailable
	}
	return f.history, f.failure
}

func (f *fakeHistory) ReadSolarDay(_ context.Context, date domain.Date, _ *time.Location) (domain.SolarDay, error) {
	f.tried[date]++
	wentDown := f.downAfter > 0 && len(f.fetched) >= f.downAfter
	if f.down || f.daysDown || wentDown || f.dropped[date] >= f.tried[date] {
		return domain.SolarDay{}, domain.ErrDeviceUnavailable
	}
	if f.unusable[date] {
		return domain.SolarDay{}, domain.ErrSolarDayUnusable
	}
	f.fetched = append(f.fetched, date)
	return domain.SolarDay{Date: date, ProductionWh: f.days[date]}, nil
}

type fakeHistoryStore struct {
	days       map[domain.Date]float64
	failures   map[domain.Date]domain.SolarCopyFailures
	err        error
	unprepared error
}

func (f *fakeHistoryStore) PrepareSolarArchive(context.Context) error { return f.unprepared }

func (f *fakeHistoryStore) ReadSolarArchive(
	context.Context, string, *time.Location,
) (domain.SolarArchive, error) {
	return domain.SolarArchive{ProductionWh: maps.Clone(f.days), Failures: maps.Clone(f.failures)}, nil
}

func (f *fakeHistoryStore) RecordSolarCopyFailure(
	_ context.Context, _ string, _ *time.Location, failure domain.SolarCopyFailure,
) error {
	if f.err != nil {
		return f.err
	}
	f.failures[failure.Date] = domain.SolarCopyFailures{
		Count: f.failures[failure.Date].Count + 1, Last: domain.DateOf(failure.Time.UTC()),
	}
	return nil
}

func (f *fakeHistoryStore) StoreSolarDay(
	_ context.Context, _ string, _ *time.Location, day domain.SolarDay,
) error {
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
		history:  domain.SolarHistory{Location: time.UTC, First: daysAgo(days)},
		days:     map[domain.Date]float64{},
		unusable: map[domain.Date]bool{},
		tried:    map[domain.Date]int{},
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
		source.unusable[daysAgo(5)] = true
		runBackfill(t, source, store, time.Minute)
		runBackfill(t, source, store, time.Minute)
		if len(store.days) != 19 || source.tried[daysAgo(5)] != 1 {
			t.Fatalf("stored %d days and tried the broken one %d times, want 19 and once a day",
				len(store.days), source.tried[daysAgo(5)])
		}

		source.unusable = nil
		runBackfill(t, source, store, 25*time.Hour+time.Minute)
		if _, stored := store.days[daysAgo(5)]; !stored {
			t.Error("the day is not stored after the next night")
		}
	})
}

func TestSolarBackfill_StopsTryingLostDays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const block = 15
		source, store := newBackfill(100)
		for n := 10; n < 10+block; n++ {
			source.unusable[daysAgo(n)] = true
		}
		runBackfill(t, source, store, time.Hour)
		if len(store.days) != 100-block {
			t.Fatalf("stored %d days, want all but the %d unusable ones", len(store.days), block)
		}

		runBackfill(t, source, store, 30*24*time.Hour)
		tried := maps.Clone(source.tried)
		runBackfill(t, source, store, 30*24*time.Hour)
		for date := range source.unusable {
			if source.tried[date] != tried[date] || tried[date] != store.failures[date].Count {
				t.Errorf("%s tried %d times, then %d times", date, tried[date], source.tried[date])
			}
		}
	})
}

// Only an answer that is unusable for a day counts against that day. An outage
// that outlasts the attempts a day gets must not cost any day.
func TestSolarBackfill_OutageCostsNoDay(t *testing.T) {
	outages := map[string]func(source *fakeHistory, store *fakeHistoryStore, down bool){
		"gateway unavailable": func(source *fakeHistory, _ *fakeHistoryStore, down bool) { source.down = down },
		"gateway overloaded by the days": func(source *fakeHistory, _ *fakeHistoryStore, down bool) {
			source.daysDown = down
		},
		"store fails": func(_ *fakeHistory, store *fakeHistoryStore, down bool) {
			store.err = nil
			if down {
				store.err = errors.New("disk full")
			}
		},
		"tables cannot be created": func(_ *fakeHistory, store *fakeHistoryStore, down bool) {
			store.unprepared = nil
			if down {
				store.unprepared = errors.New("connection refused")
			}
		},
	}
	for name, setOutage := range outages {
		t.Run(name, func(t *testing.T) {
			replaceProcessKiller(t, func() { t.Error("backfill terminated the process") })
			synctest.Test(t, func(t *testing.T) {
				const outageDays = 2 * 7
				source, store := newBackfill(100)
				setOutage(source, store, true)
				runBackfill(t, source, store, outageDays*24*time.Hour)
				if len(store.days) != 0 || len(store.failures) != 0 {
					t.Fatalf("stored %d days and recorded %d failures during the outage, want none",
						len(store.days), len(store.failures))
				}
				setOutage(source, store, false)
				runBackfill(t, source, store, time.Minute)
				if want := 100 + outageDays; len(store.days) != want {
					t.Errorf("stored %d days after the outage, want %d", len(store.days), want)
				}
			})
		})
	}
}

func TestSolarBackfill_RetriesDroppedRequestsInTheSameRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source, store := newBackfill(20)
		source.dropped = map[domain.Date]int{daysAgo(3): 1, daysAgo(4): 1, daysAgo(12): 1}
		runBackfill(t, source, store, backfillRetryDelay+time.Minute)
		if runs := source.runCount(); runs != 1 {
			t.Errorf("%d runs, want 1", runs)
		}
		if len(store.days) != 20 || len(store.failures) != 0 {
			t.Errorf("stored %d days and recorded %d failures, want 20 and 0",
				len(store.days), len(store.failures))
		}
		for date := range source.dropped {
			if source.tried[date] != 2 {
				t.Errorf("%s read %d times, want 2", date, source.tried[date])
			}
		}
	})
}

func TestSolarBackfill_GivesUpDaysThatNeverGetAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const block = 12
		source, store := newBackfill(60)
		source.dropped = map[domain.Date]int{}
		for n := 10; n < 10+block; n++ {
			source.dropped[daysAgo(n)] = math.MaxInt
		}
		runBackfill(t, source, store, time.Hour)
		if len(store.days) != 60-block || source.runCount() != 1 {
			t.Fatalf("stored %d days in %d runs, want all but the %d without an answer in 1 run",
				len(store.days), source.runCount(), block)
		}

		runBackfill(t, source, store, 30*24*time.Hour)
		tried := maps.Clone(source.tried)
		runBackfill(t, source, store, 30*24*time.Hour)
		for date := range source.dropped {
			if source.tried[date] != tried[date] || tried[date] != 2*store.failures[date].Count {
				t.Errorf("%s read %d times, then %d times, with %d failures",
					date, tried[date], source.tried[date], store.failures[date].Count)
			}
		}
	})
}

func TestSolarBackfill_OutageHalfwayCostsNoDay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source, store := newBackfill(40)
		source.downAfter = 12
		runBackfill(t, source, store, 5*time.Hour)
		if len(store.days) != 12 || len(store.failures) != 0 {
			t.Fatalf("stored %d days and recorded %d failures, want 12 and 0", len(store.days), len(store.failures))
		}
		source.downAfter = 0
		runBackfill(t, source, store, time.Minute)
		if len(store.days) != 40 {
			t.Errorf("stored %d days after the outage, want 40", len(store.days))
		}
	})
}

func TestSolarBackfill_RetriesSoonOnlyWhenGatewayIsUnavailable(t *testing.T) {
	tests := map[string]struct {
		fail          func(source *fakeHistory, store *fakeHistoryStore)
		runsFirstHour int
	}{
		"gateway unavailable": {func(source *fakeHistory, _ *fakeHistoryStore) { source.down = true }, 6},
		"gateway without history": {
			func(source *fakeHistory, _ *fakeHistoryStore) { source.failure = errors.New("status 404") }, 1,
		},
		"store fails": {func(_ *fakeHistory, store *fakeHistoryStore) { store.err = errors.New("disk full") }, 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				source, store := newBackfill(10)
				tt.fail(source, store)
				ctx, cancel := context.WithCancel(t.Context())
				go NewSolarBackfillService(source, store, testLogger()).Start(ctx)

				time.Sleep(55 * time.Minute)
				if runs := source.runCount(); runs != tt.runsFirstHour {
					t.Errorf("%d runs in the first hour, want %d", runs, tt.runsFirstHour)
				}
				time.Sleep(25 * time.Hour)
				cancel()
				synctest.Wait()
				if source.runCount() <= tt.runsFirstHour {
					t.Error("no run in the next night")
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
