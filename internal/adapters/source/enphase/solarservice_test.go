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
		reader := NewEnvoyReader(Config{EnvoyURL: testEnvoyURL, Serial: testSerial}, tokens, testLogger())
		reader.gateway.http = &http.Client{Transport: handlerTransport{
			http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("the gateway was queried without a token")
			}),
		}}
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

// A token the gateway keeps rejecting must not turn into a login per poll.
func TestSolarService_RejectedTokenBacksOff(t *testing.T) {
	const (
		pollInterval = time.Minute
		outage       = 24 * time.Hour
	)
	terminated := catchTermination(t)
	synctest.Test(t, func(t *testing.T) {
		cloud := owningCloud(t)
		tokens := openTestTokens(t, cloud, tokenFilePath(t))
		reader := NewEnvoyReader(Config{EnvoyURL: testEnvoyURL, Serial: testSerial}, tokens, testLogger())
		reader.gateway.http = &http.Client{Transport: handlerTransport{
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }),
		}}
		svc := service.NewSolarLoggingService(reader, &countingRepo{}, pollInterval, time.Hour, testLogger())
		ctx, cancel := context.WithCancel(t.Context())
		go svc.Start(ctx)

		time.Sleep(outage + time.Second)
		cancel()
		synctest.Wait()

		assertStillRunning(t, terminated)
		if got, want := cloud.loginCount(), loginsWithin(outage, pollInterval); got != want || got > 12 {
			t.Errorf("logins in %s = %d, want %d", outage, got, want)
		}
	})
}
