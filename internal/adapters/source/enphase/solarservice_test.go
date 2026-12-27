package enphase

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
	"github.com/yottabytesolutions/meterlogger/internal/service"
)

type countingRepo struct{ stored int }

func (r *countingRepo) StoreSolarData(context.Context, domain.SolarData) error {
	r.stored++
	return nil
}

func (*countingRepo) Flush(context.Context) error { return nil }

func (*countingRepo) Close() error { return nil }

// catchTermination receives the SIGTERM a service sends itself when it gives
// up. The channel is made outside the synctest bubble, where signals arrive.
func catchTermination(t *testing.T) <-chan os.Signal {
	t.Helper()
	terminated := make(chan os.Signal, 1)
	signal.Notify(terminated, syscall.SIGTERM)
	t.Cleanup(func() { signal.Stop(terminated) })
	return terminated
}

func assertStillRunning(t *testing.T, terminated <-chan os.Signal) {
	t.Helper()
	select {
	case <-terminated:
		t.Fatal("the service terminated the process")
	default:
	}
}

// loginsWithin counts the logins the budget allows when every poll wants one.
func loginsWithin(period, pollInterval time.Duration) int {
	var budget loginBudget
	start := time.Time{}.Add(time.Hour)
	logins := 0
	for now := start.Add(pollInterval); !now.After(start.Add(period)); now = now.Add(pollInterval) {
		if budget.allows(now) {
			budget = budget.spend(now)
			logins++
		}
	}
	return logins
}

// The block that Enphase puts on an address lasts for days. The process must
// neither terminate, since the restart would log in again, nor keep logging in.
func TestSolarService_BlockedLoginNeitherTerminatesNorKeepsLoggingIn(t *testing.T) {
	const pollInterval = time.Minute
	terminated := catchTermination(t)
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud := blockedCloud()
		tokens := openTestTokens(t, cloud, tokenFilePath(t))
		reader := testReader(tokens, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("the gateway was queried without a token")
		}))
		repo := &countingRepo{}
		svc := service.NewSolarLoggingService(reader, repo, pollInterval, time.Hour, testLogger())
		ctx, cancel := context.WithCancel(t.Context())
		go svc.Start(ctx)

		// Logins after 0, 6, 18, 42 and 66 hours.
		for day, wantLogins := range []int{3, 4, 5} {
			time.Sleep(24 * time.Hour)
			synctest.Wait()
			if got := cloud.loginCount(); got != wantLogins {
				t.Errorf("logins after day %d = %d, want %d", day+1, got, wantLogins)
			}
		}
		cancel()
		synctest.Wait()

		assertStillRunning(t, terminated)
		if repo.stored != 0 {
			t.Errorf("stored %d readings without a token", repo.stored)
		}
		err := svc.Availability().Check(t.Context())
		if err == nil || !strings.Contains(err.Error(), messageBlocked) {
			t.Errorf("readiness = %v, want it to report the blocked login", err)
		}
	})
}

// runFor runs the solar service on the reader for the given time and
// returns how many readings it stored.
func runFor(t *testing.T, reader *EnvoyReader, pollInterval, period time.Duration) int {
	t.Helper()
	repo := &countingRepo{}
	svc := service.NewSolarLoggingService(reader, repo, pollInterval, 365*24*time.Hour, testLogger())
	ctx, cancel := context.WithCancel(t.Context())
	go svc.Start(ctx)
	time.Sleep(period + time.Second)
	cancel()
	synctest.Wait()
	return repo.stored
}

// A token the gateway keeps rejecting must not turn into a login per poll.
func TestSolarService_RejectedTokenBacksOff(t *testing.T) {
	const (
		pollInterval = time.Minute
		outage       = 24 * time.Hour
		wantLogins   = 11
	)
	terminated := catchTermination(t)
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud := owningCloud(t)
		tokens := openTestTokens(t, cloud, tokenFilePath(t))
		reader := testReader(tokens, fakeEnvoy{accept: func(string) bool { return false }})

		stored := runFor(t, reader, pollInterval, outage)

		assertStillRunning(t, terminated)
		if got := cloud.loginCount(); got != wantLogins || got != loginsWithin(outage, pollInterval) || stored != 0 {
			t.Errorf("logins in %s = %d, stored = %d, want %d and 0", outage, got, stored, wantLogins)
		}
	})
}

// One 401 while Enphase blocks logins: the token is still good, so the next
// poll must deliver data again, at the price of the one login the budget allows.
func TestSolarService_Transient401WhileLoginsAreBlocked(t *testing.T) {
	const (
		pollInterval = time.Minute
		period       = 48 * time.Hour
		polls        = int(period / pollInterval)
	)
	terminated := catchTermination(t)
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud, path := blockedCloud(), tokenFilePath(t)
		token := yearToken(t)
		storeState(t, path, tokenState{Serial: testSerial, Token: heldToken(t, token), Obtained: time.Now()})
		hiccup := time.Now().Add(3 * time.Hour)
		reader := testReader(openTestTokens(t, cloud, path), fakeEnvoy{accept: func(got string) bool {
			return got == token && !time.Now().Equal(hiccup)
		}})

		stored := runFor(t, reader, pollInterval, period)

		assertStillRunning(t, terminated)
		if stored != polls-1 {
			t.Errorf("stored %d readings in %d polls, want all but the one that got the 401", stored, polls)
		}
		assertLogins(t, cloud, 1)
	})
}

// A gateway that accepts every new token for one poll and then rejects it
// must not earn a login per poll.
func TestSolarService_AcceptThenRejectLoopBacksOff(t *testing.T) {
	const (
		pollInterval = time.Minute
		day          = 24 * time.Hour
		wantLogins   = 11
	)
	terminated := catchTermination(t)
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud := owningCloud(t)
		firstSeen := map[string]time.Time{}
		reader := testReader(openTestTokens(t, cloud, tokenFilePath(t)), fakeEnvoy{accept: func(token string) bool {
			if _, seen := firstSeen[token]; !seen {
				firstSeen[token] = time.Now()
			}
			return time.Now().Equal(firstSeen[token])
		}})

		stored := runFor(t, reader, pollInterval, day)

		assertStillRunning(t, terminated)
		if got := cloud.loginCount(); got != wantLogins || stored != wantLogins {
			t.Errorf("logins in a day = %d, readings = %d, want %d of each", got, stored, wantLogins)
		}
	})
}

// A token is replaced in its refresh window. On a healthy system
// that login must never wait, however short the token lives: installer tokens
// last about 12 hours.
func TestSolarService_HealthyRefreshesNeverWait(t *testing.T) {
	const (
		pollInterval = 5 * time.Minute
		period       = 30 * 24 * time.Hour
		polls        = int(period / pollInterval)
	)
	tests := []struct {
		lifetime   time.Duration
		wantLogins int
	}{
		{6 * time.Hour, 160},
		{12 * time.Hour, 80},
		{24 * time.Hour, 40},
		{180 * 24 * time.Hour, 1},
		{365 * 24 * time.Hour, 1},
	}
	terminated := catchTermination(t)
	for _, tt := range tests {
		t.Run(tt.lifetime.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				atPresent()
				cloud := &fakeCloud{
					issue: func() string { return signedToken(t, time.Now(), time.Now().Add(tt.lifetime)) },
				}
				store := &memoryState{}
				tokens := openStoredTokens(t, cloud, store, testLogger())
				reader := testReader(tokens, fakeEnvoy{accept: func(token string) bool {
					return token == store.stored().Token.Raw
				}})

				stored := runFor(t, reader, pollInterval, period)

				assertStillRunning(t, terminated)
				if stored != polls {
					t.Errorf("stored %d readings in %d polls, want one per poll", stored, polls)
				}
				if got := cloud.loginCount(); got != tt.wantLogins || store.stored().Login.Attempts > 1 {
					t.Errorf("logins = %d, count = %d, want %d logins that each start a new count",
						got, store.stored().Login.Attempts, tt.wantLogins)
				}
			})
		})
	}
}

// The refresh of an owner token starts 30 days before it expires. While
// Enphase blocks the login for all of that time, the gateway still takes the
// old token: every poll must deliver, and the logins must follow the budget.
func TestSolarService_BlockedRefreshKeepsDeliveringUntilTheExpiry(t *testing.T) {
	const (
		pollInterval = 5 * time.Minute
		lifetime     = 180 * 24 * time.Hour
		period       = maxRefreshWindow - pollInterval
		polls        = int(period / pollInterval)
		wantLogins   = 32
	)
	terminated := catchTermination(t)
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		issued := time.Now().Add(maxRefreshWindow - lifetime)
		token := signedToken(t, issued, issued.Add(lifetime))
		store := &memoryState{state: tokenState{
			Serial: testSerial, Token: heldToken(t, token), Obtained: issued,
			Login: loginBudget{Attempts: 1, LastAttempt: issued, NextLoginAfter: issued.Add(time.Minute)},
		}}
		cloud := blockedCloud()
		tokens := openStoredTokens(t, cloud, store, testLogger())
		reader := testReader(tokens, fakeEnvoy{accept: func(got string) bool { return got == token }})

		stored := runFor(t, reader, pollInterval, period)

		assertStillRunning(t, terminated)
		if stored != polls {
			t.Errorf("stored %d readings in %d polls, want one per poll until the expiry", stored, polls)
		}
		// After 0, 6 and 18 hours, then every 24 hours.
		assertLogins(t, cloud, wantLogins)
	})
}
