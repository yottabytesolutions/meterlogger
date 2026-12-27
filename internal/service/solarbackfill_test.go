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
	if f.down || f.broken[date] {
		return domain.SolarDay{}, domain.ErrDeviceUnavailable
	}
	f.fetched = append(f.fetched, date)
	return domain.SolarDay{Date: date, Start: date.Start(history.Location), ProductionWh: f.days[date]}, nil
}

type fakeHistoryStore struct {
	days map[domain.Date]float64
	err  error
}

func (f *fakeHistoryStore) CompleteSolarDays(
	context.Context, string, *time.Location,
) (map[domain.Date]float64, error) {
	return maps.Clone(f.days), nil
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
		history: domain.SolarHistory{Location: time.UTC, First: daysAgo(days), ProductionWh: map[domain.Date]float64{}},
		days:    map[domain.Date]float64{},
		broken:  map[domain.Date]bool{},
	}
	for n := 1; n <= days; n++ {
		source.days[daysAgo(n)] = 1000
		source.history.ProductionWh[daysAgo(n)] = 1000
	}
	return source, &fakeHistoryStore{days: map[domain.Date]float64{}}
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
		if len(source.fetched) != refreshedDays {
			t.Errorf("second run fetched %d days, want only the %d recent ones", len(source.fetched), refreshedDays)
		}
	})
}

func TestSolarBackfill_RepairsStoredHistory(t *testing.T) {
	tests := map[string]struct {
		change func(source *fakeHistory, store *fakeHistoryStore)
		want   []domain.Date
	}{
		"deleted day": {
			func(_ *fakeHistory, store *fakeHistoryStore) { delete(store.days, daysAgo(50)) },
			[]domain.Date{daysAgo(50)},
		},
		"different production": {
			func(_ *fakeHistory, store *fakeHistoryStore) { store.days[daysAgo(60)] = 900 },
			[]domain.Date{daysAgo(60)},
		},
		"rounding difference": {
			func(_ *fakeHistory, store *fakeHistoryStore) { store.days[daysAgo(60)] = 1010 },
			nil,
		},
		"day the gateway does not list": {
			func(source *fakeHistory, _ *fakeHistoryStore) { delete(source.history.ProductionWh, daysAgo(70)) },
			nil,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				source, store := newBackfill(100)
				store.days = maps.Clone(source.days)
				tt.change(source, store)
				runBackfill(t, source, store, time.Minute)
				if got := source.fetched[refreshedDays:]; !slices.Equal(got, tt.want) {
					t.Errorf("fetched %v, want %v", got, tt.want)
				}
			})
		})
	}
}

func TestSolarBackfill_SkipsFailingDays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source, store := newBackfill(20)
		source.broken[daysAgo(5)] = true
		source.days[daysAgo(8)] = 0
		runBackfill(t, source, store, time.Minute)
		if len(store.days) != 18 {
			t.Fatalf("stored %d days, want all but the broken and the unexpectedly empty one", len(store.days))
		}

		source.broken = nil
		source.days[daysAgo(8)] = 1000
		runBackfill(t, source, store, 25*time.Hour+time.Minute)
		if len(store.days) != 21 {
			t.Errorf("stored %d days after the next night, want 21", len(store.days))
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
