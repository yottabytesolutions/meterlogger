package enphase

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const (
	logLoginFailed   = "enphase login failed"
	messageBlocked   = "Enphase blocks logins from this address or account"
	messageNotBefore = "next enphase login not before"
)

// owningCloud issues a year token on every login, as Enphase does for an owner.
func owningCloud(t *testing.T) *fakeCloud {
	t.Helper()
	return &fakeCloud{issue: func() string { return yearToken(t) }}
}

func tokenFilePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "enphase.json")
}

// openTestTokens keeps the state in memory when no file is given.
func openTestTokens(t *testing.T, cloud *fakeCloud, tokenFile string) *LoginTokens {
	t.Helper()
	return openTestTokensLogged(t, cloud, tokenFile, testLogger())
}

func openTestTokensLogged(t *testing.T, cloud *fakeCloud, tokenFile string, logger *slog.Logger) *LoginTokens {
	t.Helper()
	var store stateStore = &memoryState{}
	if tokenFile != "" {
		store = stateFile{path: tokenFile}
	}
	tokens, err := openLoginTokens(cloud.login(logger), store, logger)
	if err != nil {
		t.Fatalf("openLoginTokens() error: %v", err)
	}
	return tokens
}

func storedState(t *testing.T, path string) tokenState {
	t.Helper()
	stored, err := stateFile{path: path}.Load()
	if err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
	return stored
}

func mustToken(t *testing.T, tokens *LoginTokens) string {
	t.Helper()
	token, err := tokens.Token(t.Context())
	if err != nil || token == "" {
		t.Fatalf("Token() = %q, %v, want a token", token, err)
	}
	return token
}

func assertUnavailable(t *testing.T, tokens *LoginTokens, wantMessage string) {
	t.Helper()
	token, err := tokens.Token(t.Context())
	if token != "" || !errors.Is(err, domain.ErrDeviceUnavailable) || !strings.Contains(err.Error(), wantMessage) {
		t.Fatalf("Token() = %q, %v, want an unavailable error with %q", token, err, wantMessage)
	}
}

func assertLogins(t *testing.T, cloud *fakeCloud, want int) {
	t.Helper()
	if got := cloud.loginCount(); got != want {
		t.Fatalf("logins = %d, want %d", got, want)
	}
}

func TestLoginTokens_RestartReusesTheStoredToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, file := owningCloud(t), tokenFilePath(t)
		first := mustToken(t, openTestTokens(t, cloud, file))
		assertLogins(t, cloud, 1)

		for range 3 {
			time.Sleep(24 * time.Hour)
			if got := mustToken(t, openTestTokens(t, cloud, file)); got != first {
				t.Errorf("token after a restart differs from the stored one")
			}
		}
		assertLogins(t, cloud, 1)
	})
}

func TestLoginTokens_FileOfAnotherGatewayIsReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, path := owningCloud(t), tokenFilePath(t)
		other := tokenState{
			Serial: "999999999999",
			Token:  yearToken(t),
			Login:  loginBudget{Failures: 9, NextLoginAfter: time.Now().Add(time.Hour)},
		}
		if err := (stateFile{path: path}).Save(other); err != nil {
			t.Fatal(err)
		}

		token := mustToken(t, openTestTokens(t, cloud, path))

		assertLogins(t, cloud, 1)
		stored := storedState(t, path)
		if stored.Serial != testSerial || stored.Token != token || stored.Login.Failures != 1 {
			t.Errorf("stored state = %+v, want the new token for %s", stored, testSerial)
		}
	})
}

func TestLoginTokens_RefreshesInTheLastTenthOfTheLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud := &fakeCloud{issue: func() string { return signedToken(t, time.Now(), time.Now().Add(10*time.Hour)) }}
		tokens := openTestTokens(t, cloud, tokenFilePath(t))
		first := mustToken(t, tokens)
		tokens.Accepted(t.Context())

		time.Sleep(9*time.Hour - time.Second)
		if got := mustToken(t, tokens); got != first {
			t.Error("token replaced before the last tenth of its lifetime")
		}
		assertLogins(t, cloud, 1)

		time.Sleep(time.Second)
		if got := mustToken(t, tokens); got == first {
			t.Error("token not replaced in the last tenth of its lifetime")
		}
		assertLogins(t, cloud, 2)
	})
}

func TestLoginTokens_FailedRefreshKeepsTheValidToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud := &fakeCloud{issue: func() string { return signedToken(t, time.Now(), time.Now().Add(10*time.Hour)) }}
		logger, logged := capturedLogger()
		tokens := openTestTokensLogged(t, cloud, tokenFilePath(t), logger)
		first := mustToken(t, tokens)
		tokens.Accepted(t.Context())
		cloud.set(func(c *fakeCloud) { c.loginStatus = http.StatusNotAcceptable })

		time.Sleep(9 * time.Hour)
		for range 30 {
			if got := mustToken(t, tokens); got != first {
				t.Fatal("a failed refresh took the valid token away")
			}
			tokens.Accepted(t.Context())
			time.Sleep(time.Minute)
		}

		// Refresh logins at 0, 2, 6 and 14 minutes into the refresh window: the
		// first login is under a day old, so it still counts.
		assertLogins(t, cloud, 1+4)
		if got := logged.count(logLoginFailed); got != 4 {
			t.Errorf("logged %d failed logins, want one line per attempt (4)", got)
		}

		time.Sleep(time.Hour)
		assertUnavailable(t, tokens, messageBlocked)
	})
}

func TestLoginTokens_RejectionOfAnOlderTokenIsIgnored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud := owningCloud(t)
		tokens := openTestTokens(t, cloud, "")
		current := mustToken(t, tokens)

		tokens.Rejected(t.Context(), "older-token")

		if got := mustToken(t, tokens); got != current {
			t.Error("the rejection of an older token dropped the current one")
		}
		assertLogins(t, cloud, 1)
	})
}

func TestLoginTokens_DeferredLoginSurvivesARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, file := blockedCloud(), tokenFilePath(t)
		assertUnavailable(t, openTestTokens(t, cloud, file), messageBlocked)
		assertUnavailable(t, openTestTokens(t, cloud, file), messageNotBefore)
		assertLogins(t, cloud, 1)

		time.Sleep(time.Minute)
		assertUnavailable(t, openTestTokens(t, cloud, file), messageBlocked)
		assertUnavailable(t, openTestTokens(t, cloud, file), messageNotBefore)
		time.Sleep(2*time.Minute - time.Second)
		assertUnavailable(t, openTestTokens(t, cloud, file), messageNotBefore)
		assertLogins(t, cloud, 2)
	})
}

func TestLoginTokens_BlockedLoginSaysWhenTheNextAttemptIs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tokens := openTestTokens(t, blockedCloud(), "")
		next := time.Now().Add(time.Minute).UTC().Format(time.RFC3339)

		assertUnavailable(t, tokens, messageBlocked+" (HTTP 406 on login); "+messageNotBefore+" "+next)
		assertUnavailable(t, tokens, messageBlocked+" (HTTP 406 on login); "+messageNotBefore+" "+next)
	})
}

func TestLoginTokens_HonoursRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud := &fakeCloud{loginStatus: http.StatusTooManyRequests, retryAfter: "3600"}
		tokens := openTestTokens(t, cloud, "")
		assertUnavailable(t, tokens, messageBlocked)

		time.Sleep(time.Hour - time.Second)
		assertUnavailable(t, tokens, messageNotBefore)
		assertLogins(t, cloud, 1)

		time.Sleep(time.Second)
		assertUnavailable(t, tokens, messageBlocked)
		assertLogins(t, cloud, 2)
	})
}

func TestLoginTokens_UnusableIssuedToken(t *testing.T) {
	tests := map[string]func() string{
		"not a token":     func() string { return "<html>maintenance</html>" },
		"expired already": func() string { return signedToken(t, time.Time{}, time.Now().Add(-time.Hour)) },
	}
	for name, issue := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cloud := &fakeCloud{issue: issue}
				tokens := openTestTokens(t, cloud, "")
				assertUnavailable(t, tokens, "enphase token request")
				assertUnavailable(t, tokens, messageNotBefore)
				assertLogins(t, cloud, 1)
			})
		})
	}
}

func TestLoginTokens_ConcurrentCallersShareOneLogin(t *testing.T) {
	cloud := owningCloud(t)
	tokens := openTestTokens(t, cloud, tokenFilePath(t))

	var callers sync.WaitGroup
	for range 8 {
		callers.Go(func() {
			if _, err := tokens.Token(t.Context()); err != nil {
				t.Errorf("Token() error: %v", err)
			}
			tokens.Accepted(t.Context())
		})
	}
	callers.Wait()

	assertLogins(t, cloud, 1)
}

func TestLoginTokens_NoSecretInLogsOrErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		issued := yearToken(t)
		cloud := &fakeCloud{issue: func() string { return issued }}
		logger, logged := capturedLogger()
		tokens := openTestTokensLogged(t, cloud, tokenFilePath(t), logger)
		var failures []string
		poll := func() {
			token, tokenErr := tokens.Token(t.Context())
			if tokenErr != nil {
				failures = append(failures, tokenErr.Error())
			}
			tokens.Rejected(t.Context(), token)
			time.Sleep(25 * time.Hour)
		}

		for _, status := range []int{http.StatusNotAcceptable, http.StatusUnauthorized, http.StatusBadGateway} {
			cloud.set(func(c *fakeCloud) { c.loginStatus, c.retryAfter = status, "60" })
			poll()
		}
		cloud.set(func(c *fakeCloud) { c.loginStatus, c.tokenStatus = http.StatusOK, http.StatusForbidden })
		poll()
		cloud.set(func(c *fakeCloud) { c.tokenStatus = http.StatusOK })
		poll()

		if len(failures) != 4 || cloud.loginCount() != 5 {
			t.Fatalf("failures = %d, logins = %d, want 4 and 5", len(failures), cloud.loginCount())
		}
		assertNoSecret(t, "errors", strings.Join(failures, "\n"), issued)
		assertNoSecret(t, "log", logged.String(), issued)
	})
}

func TestOpenLoginTokens_UnusableFile(t *testing.T) {
	dir := t.TempDir()
	corrupt, badToken := filepath.Join(dir, "corrupt.json"), filepath.Join(dir, "token.json")
	if err := os.WriteFile(corrupt, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badToken, []byte(`{"serial":"`+testSerial+`","token":"s3cret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	readOnly := filepath.Join(dir, "readonly")
	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name       string
		path       string
		wantAdvice bool
	}{
		{"corrupt file", corrupt, false},
		{"unreadable token", badToken, false},
		{"path is a directory", readOnly, false},
		{"missing directory", filepath.Join(dir, "missing", "enphase.json"), true},
	}
	// Permissions do not hold root back.
	if os.Geteuid() != 0 {
		tests = append(tests, struct {
			name       string
			path       string
			wantAdvice bool
		}{"read-only directory", filepath.Join(readOnly, "enphase.json"), true})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cloud := &fakeCloud{}
			_, err := openLoginTokens(cloud.login(testLogger()), stateFile{path: tt.path}, testLogger())
			if err == nil || !strings.Contains(err.Error(), tt.path) {
				t.Fatalf("openLoginTokens() error = %v, want one that names %s", err, tt.path)
			}
			if got := strings.Contains(err.Error(), tokenFileAdvice); got != tt.wantAdvice {
				t.Errorf("error = %v, want the advice on the config keys: %t", err, tt.wantAdvice)
			}
			assertNoSecret(t, "error", err.Error(), "s3cret")
			assertLogins(t, cloud, 0)
		})
	}
}

// A file that is mounted on its own cannot be replaced by a rename. A
// directory in its place fails the same way, at the same step.
func TestOpenLoginTokens_ChecksThatTheFileCanBeReplaced(t *testing.T) {
	path := tokenFilePath(t)
	store := &renameFails{stateFile{path: path}}

	_, err := openLoginTokens((&fakeCloud{}).login(testLogger()), store, testLogger())

	if !errors.Is(err, errRename) || !strings.Contains(err.Error(), tokenFileAdvice) {
		t.Errorf("openLoginTokens() error = %v, want the failed save with the advice", err)
	}
}

var errRename = errors.New("device or resource busy")

type renameFails struct{ stateFile }

func (renameFails) Save(tokenState) error { return errRename }

func TestOpenLoginTokens_WithoutTokenFile(t *testing.T) {
	_, err := OpenLoginTokens(LoginConfig{User: testUser, Password: testPassword, Serial: testSerial}, testLogger())
	if err == nil || !strings.Contains(err.Error(), tokenFileAdvice) {
		t.Errorf("OpenLoginTokens() error = %v, want the advice on the config keys", err)
	}
}

func TestOpenLoginTokens_CreatesTheFile(t *testing.T) {
	path := tokenFilePath(t)
	cfg := LoginConfig{User: testUser, Password: testPassword, Serial: testSerial, TokenFile: path}

	if _, err := OpenLoginTokens(cfg, testLogger()); err != nil {
		t.Fatalf("OpenLoginTokens() error: %v", err)
	}

	if stored := storedState(t, path); stored != (tokenState{Serial: testSerial}) {
		t.Errorf("stored state = %+v, want an empty one for the gateway", stored)
	}
}

// A state written while the clock was ten years ahead must not stop logins
// for ten years.
func TestOpenLoginTokens_RepairsAStateFromAWrongClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, path := owningCloud(t), tokenFilePath(t)
		tenYears := time.Now().AddDate(10, 0, 0)
		wrong := tokenState{
			Serial: testSerial,
			Login:  loginBudget{Failures: -3, LastAttempt: tenYears, NextLoginAfter: tenYears},
		}
		if err := (stateFile{path: path}).Save(wrong); err != nil {
			t.Fatal(err)
		}

		tokens := openTestTokens(t, cloud, path)

		want := loginBudget{LastAttempt: time.Now(), NextLoginAfter: time.Now().Add(maxLoginWait)}
		stored := storedState(t, path).Login
		if stored.Failures != 0 || !stored.LastAttempt.Equal(want.LastAttempt) ||
			!stored.NextLoginAfter.Equal(want.NextLoginAfter) {
			t.Errorf("stored budget = %+v, want %+v", stored, want)
		}
		time.Sleep(maxLoginWait - time.Second)
		assertUnavailable(t, tokens, messageNotBefore)
		time.Sleep(time.Second)
		mustToken(t, tokens)
		assertLogins(t, cloud, 1)
	})
}

func TestLoginTokens_RejectedTokenIsReplacedOnceThenBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, path := owningCloud(t), tokenFilePath(t)
		tokens := openTestTokens(t, cloud, path)
		first := mustToken(t, tokens)
		time.Sleep(24 * time.Hour)
		tokens.Accepted(t.Context())

		tokens.Rejected(t.Context(), first)
		if stored := storedState(t, path); stored.Token != first || !stored.Rejected {
			t.Errorf("stored state after the rejection = %+v, want the marked token", stored)
		}
		second := mustToken(t, tokens)
		if stored := storedState(t, path); second == first || stored.Token != second || stored.Rejected {
			t.Errorf("stored state after the login = %+v, want a new, unmarked token", stored)
		}
		assertLogins(t, cloud, 2)

		tokens.Rejected(t.Context(), second)
		time.Sleep(time.Minute - time.Second)
		if got := mustToken(t, tokens); got != second {
			t.Error("a rejected token was dropped before a login replaced it")
		}
		assertLogins(t, cloud, 2)

		time.Sleep(time.Second)
		third := mustToken(t, tokens)
		assertLogins(t, cloud, 3)
		tokens.Rejected(t.Context(), third)
		time.Sleep(2*time.Minute - time.Second)
		mustToken(t, tokens)
		assertLogins(t, cloud, 3)
	})
}

// One 401 from the gateway while Enphase blocks logins must not cost the
// token: the gateway may accept it again on the next poll.
func TestLoginTokens_RejectedTokenStaysInUseWhileLoginsFail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, path := owningCloud(t), tokenFilePath(t)
		tokens := openTestTokens(t, cloud, path)
		token := mustToken(t, tokens)
		cloud.set(func(c *fakeCloud) { c.loginStatus = http.StatusNotAcceptable })
		time.Sleep(48 * time.Hour)
		tokens.Accepted(t.Context())

		tokens.Rejected(t.Context(), token)
		tokens.Rejected(t.Context(), token)
		for range 10 {
			if got := mustToken(t, tokens); got != token {
				t.Fatal("the rejected token was not handed out again")
			}
		}
		assertLogins(t, cloud, 2)

		if got := mustToken(t, openTestTokens(t, cloud, path)); got != token {
			t.Error("a restart lost the rejected token")
		}
		time.Sleep(time.Minute)
		mustToken(t, openTestTokens(t, cloud, path))
		assertLogins(t, cloud, 3)

		tokens.Accepted(t.Context())
		if storedState(t, path).Rejected {
			t.Error("the acceptance did not clear the rejection")
		}
		for range 48 {
			time.Sleep(time.Hour)
			mustToken(t, tokens)
		}
		assertLogins(t, cloud, 3)
	})
}

// A gateway that accepts a new token once must not clear the backoff.
func TestLoginTokens_BackoffClearsAfterADayOfAcceptedTokens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, path := blockedCloud(), tokenFilePath(t)
		cloud.issue = func() string { return yearToken(t) }
		tokens := openTestTokens(t, cloud, path)
		for range 4 {
			assertUnavailable(t, tokens, messageBlocked)
			time.Sleep(time.Hour)
		}
		cloud.set(func(c *fakeCloud) { c.loginStatus = http.StatusOK })
		mustToken(t, tokens)

		for _, step := range []struct {
			wait         time.Duration
			wantFailures int
		}{{0, 5}, {provenAfter - time.Second, 5}, {time.Second, 0}} {
			time.Sleep(step.wait)
			tokens.Accepted(t.Context())
			if got := storedState(t, path).Login.Failures; got != step.wantFailures {
				t.Errorf("failures %s later = %d, want %d", step.wait, got, step.wantFailures)
			}
		}
		assertLogins(t, cloud, 5)
	})
}

func TestLoginTokens_NoLoginWhenTheAttemptCannotBeRecorded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		diskFull := errors.New("no space left on device")
		cloud := &fakeCloud{issue: func() string { return signedToken(t, time.Now(), time.Now().Add(10*time.Hour)) }}
		logger, logged := capturedLogger()
		store := &memoryState{}
		tokens, err := openLoginTokens(cloud.login(logger), store, logger)
		if err != nil {
			t.Fatal(err)
		}
		token := mustToken(t, tokens)
		store.failNextSaves(diskFull)

		time.Sleep(9 * time.Hour)
		for range 3 {
			if got := mustToken(t, tokens); got != token {
				t.Fatal("the valid token was not handed out")
			}
			time.Sleep(time.Minute)
		}
		if got := logged.count("level=ERROR msg=\"enphase login not attempted"); got != 3 {
			t.Errorf("logged %d refreshes that could not happen, want 3: %s", got, logged)
		}

		time.Sleep(time.Hour)
		_, err = tokens.Token(t.Context())
		if !errors.Is(err, domain.ErrDeviceUnavailable) || !errors.Is(err, diskFull) {
			t.Errorf("Token() error = %v, want an unavailable error that wraps the save error", err)
		}
		assertLogins(t, cloud, 1)
	})
}

func TestLoginTokens_KeepsTheTokenWhenSavingItFails(t *testing.T) {
	logger, logged := capturedLogger()
	cloud := owningCloud(t)
	store := &memoryState{failFrom: 3, err: errors.New("no space left on device")}
	tokens, err := openLoginTokens(cloud.login(logger), store, logger)
	if err != nil {
		t.Fatal(err)
	}

	token := mustToken(t, tokens)
	tokens.Rejected(t.Context(), token)

	if got := mustToken(t, tokens); got != token {
		t.Error("the token was lost with the failed save")
	}
	if got := logged.count("failed to save the enphase token file"); got != 2 {
		t.Errorf("logged %d save failures, want 2", got)
	}
	assertNoSecret(t, "log", logged.String(), token)
	assertLogins(t, cloud, 1)
}

// A probe next to the service, or a second container, shares the file.
func TestLoginTokens_SecondProcessAdoptsWhatTheFirstStored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, path := owningCloud(t), tokenFilePath(t)
		first, second := openTestTokens(t, cloud, path), openTestTokens(t, cloud, path)

		token := mustToken(t, first)
		if got := mustToken(t, second); got != token {
			t.Error("the second process did not adopt the stored token")
		}
		assertLogins(t, cloud, 1)
	})
}

func TestLoginTokens_SecondProcessAdoptsTheBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, path := blockedCloud(), tokenFilePath(t)
		first, second := openTestTokens(t, cloud, path), openTestTokens(t, cloud, path)

		assertUnavailable(t, first, messageBlocked)
		assertUnavailable(t, second, messageNotBefore)
		assertLogins(t, cloud, 1)
	})
}

// An internet outage is no reason to back off for a day: no login reached
// Enphase.
func TestLoginTokens_UnreachedLoginDoesNotCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, path := owningCloud(t), tokenFilePath(t)
		cloud.dialErr = &net.OpError{Op: dialOperation, Net: "tcp", Err: errors.New("network is unreachable")}
		tokens := openTestTokens(t, cloud, path)

		for range 18 * 60 / 5 {
			assertUnavailable(t, tokens, "network is unreachable")
			time.Sleep(unreachedWait)
		}
		if got := storedState(t, path).Login.Failures; got != 0 {
			t.Errorf("failures after the outage = %d, want 0", got)
		}

		cloud.set(func(c *fakeCloud) { c.dialErr = nil })
		mustToken(t, tokens)
		assertLogins(t, cloud, 1)
	})
}

func TestLoginTokens_UnreachedLoginWaitsFiveMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud := owningCloud(t)
		cloud.dialErr = &net.DNSError{Err: "no such host", Name: "enlighten.enphaseenergy.com", IsNotFound: true}
		store := &memoryState{}
		tokens, err := openLoginTokens(cloud.login(testLogger()), store, testLogger())
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()

		assertUnavailable(t, tokens, "no such host")

		want := loginBudget{NextLoginAfter: started.Add(unreachedWait)}
		if got := store.stored().Login; got != want {
			t.Errorf("budget = %+v, want %+v", got, want)
		}
	})
}

// A login that Enphase accepted and never answered may have counted there.
func TestLoginTokens_HangingLoginCountsAsOneAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, path := owningCloud(t), tokenFilePath(t)
		cloud.hang = true
		tokens := openTestTokens(t, cloud, path)
		started := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()

		_, err := tokens.Token(ctx)

		if !errors.Is(err, domain.ErrDeviceUnavailable) || time.Since(started) != 30*time.Second {
			t.Errorf(
				"Token() returned %v after %s, want an unavailable error at the deadline",
				err,
				time.Since(started),
			)
		}
		assertUnavailable(t, tokens, messageNotBefore)
		assertLogins(t, cloud, 1)
		if got := storedState(t, path).Login.Failures; got != 1 {
			t.Errorf("failures = %d, want 1", got)
		}
	})
}
