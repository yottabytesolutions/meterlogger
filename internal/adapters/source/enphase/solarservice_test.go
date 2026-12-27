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
	const (
		pollInterval = time.Minute
		outage       = 72 * time.Hour
		wantLogins   = 13
	)
	terminated := catchTermination(t)
	synctest.Test(t, func(t *testing.T) {
		cloud := blockedCloud()
		tokens := openTestTokens(t, cloud, tokenFilePath(t))
		reader := testReader(tokens, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("the gateway was queried without a token")
		}))
		repo := &countingRepo{}
		svc := service.NewSolarLoggingService(reader, repo, pollInterval, time.Hour, testLogger())
		ctx, cancel := context.WithCancel(t.Context())
		go svc.Start(ctx)

		time.Sleep(outage + time.Second)
		cancel()
		synctest.Wait()

		assertStillRunning(t, terminated)
		if got := cloud.loginCount(); got != wantLogins || got != loginsWithin(outage, pollInterval) {
			t.Errorf("logins in %s = %d, want %d", outage, got, wantLogins)
		}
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
		cloud, path := blockedCloud(), tokenFilePath(t)
		token := yearToken(t)
		valid := tokenState{Serial: testSerial, Token: token, Obtained: time.Now()}
		if err := (stateFile{path: path}).Save(valid); err != nil {
			t.Fatal(err)
		}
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
