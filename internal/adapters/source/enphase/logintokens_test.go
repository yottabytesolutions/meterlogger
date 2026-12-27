package enphase

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const (
	logLoginFailed   = "msg=\"enphase login failed\""
	logFileUnusable  = "level=ERROR msg=\"enphase token file unusable"
	messageBlocked   = "Enphase blocks logins from this address or account"
	messageNotBefore = "next enphase login not before"
	messageServerErr = "enphase login failed with HTTP 500"
)

// owningCloud issues a year token on every login, as Enphase does for an owner.
func owningCloud(t *testing.T) *fakeCloud {
	t.Helper()
	return &fakeCloud{issue: func() string { return yearToken(t) }}
}

// failingCloud answers every login with a server error, which is no block.
func failingCloud() *fakeCloud {
	return &fakeCloud{loginStatus: http.StatusInternalServerError}
}

func tokenFilePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "enphase.json")
}

func openTestTokens(t *testing.T, cloud *fakeCloud, tokenFile string) *LoginTokens {
	t.Helper()
	return openStoredTokens(t, cloud, stateFile{path: tokenFile}, testLogger())
}

func openStoredTokens(t *testing.T, cloud *fakeCloud, storage stateStorage, logger *slog.Logger) *LoginTokens {
	t.Helper()
	tokens, err := openLoginTokens(t.Context(), cloud.login(logger), storage, logger)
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

func storeState(t *testing.T, path string, state tokenState) {
	t.Helper()
	if err := (stateFile{path: path}).Save(state); err != nil {
		t.Fatalf("save %s: %v", path, err)
	}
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
		atPresent()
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

func TestLoginTokens_UsableTokenCostsNoWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		store := &memoryState{}
		tokens := openStoredTokens(t, owningCloud(t), store, testLogger())
		token := mustToken(t, tokens)
		tokens.Accepted(t.Context())
		saves := store.saveCount()

		for range 100 {
			time.Sleep(time.Minute)
			mustToken(t, tokens)
			tokens.Accepted(t.Context())
			tokens.Rejected(t.Context(), "another-token")
		}

		if got := store.saveCount(); got != saves || store.stored().Token.Raw != token {
			t.Errorf("saves in 100 polls with a good token = %d, want 0", got-saves)
		}
	})
}

func TestLoginTokens_FileOfAnotherGatewayIsReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud, path := owningCloud(t), tokenFilePath(t)
		storeState(t, path, tokenState{
			Serial:   "999999999999",
			Token:    heldToken(t, yearToken(t)),
			Obtained: time.Now(),
			Login:    loginBudget{Attempts: 9, NextLoginAfter: time.Now().Add(time.Hour)},
		})

		token := mustToken(t, openTestTokens(t, cloud, path))

		assertLogins(t, cloud, 1)
		stored := storedState(t, path)
		if stored.Serial != testSerial || stored.Token.Raw != token || stored.Login.Attempts != 1 {
			t.Errorf("stored state = %+v, want the new token for %s", stored, testSerial)
		}
	})
}

func TestOpenLoginTokens_UnusableFile(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte(`{"token":{"jwt":"s3cret"`), 0o600); err != nil {
		t.Fatal(err)
	}
	readOnly := filepath.Join(dir, "readonly")
	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(dir, "unreadable.json")
	if err := os.WriteFile(unreadable, []byte("{}"), 0o000); err != nil {
		t.Fatal(err)
	}
	tests := map[string]string{
		"corrupt file":        corrupt,
		"path is a directory": readOnly,
		"missing directory":   filepath.Join(dir, "missing", "enphase.json"),
	}
	// Permissions do not hold root back.
	if os.Geteuid() != 0 {
		tests["read-only directory"] = filepath.Join(readOnly, "enphase.json")
		tests["file of another user"] = unreadable
	}
	for name, path := range tests {
		t.Run(name, func(t *testing.T) {
			cloud := &fakeCloud{}
			_, err := openLoginTokens(t.Context(), cloud.login(testLogger()), stateFile{path: path}, testLogger())
			if !errors.Is(err, errTokenFile) || !strings.Contains(err.Error(), path) {
				t.Fatalf("openLoginTokens() error = %v, want one that names %s", err, path)
			}
			for _, advice := range []string{"Enphase.TokenFile", "Enphase.Token", "100:102"} {
				if !strings.Contains(err.Error(), advice) {
					t.Errorf("error = %v, want it to mention %s", err, advice)
				}
			}
			assertNoSecret(t, "error", err.Error(), "s3cret")
			assertLogins(t, cloud, 0)
		})
	}
}

// A file that is mounted on its own cannot be replaced by a rename.
func TestOpenLoginTokens_ChecksThatTheFileCanBeReplaced(t *testing.T) {
	store := &renameFails{stateFile{path: tokenFilePath(t)}}

	_, err := openLoginTokens(t.Context(), (&fakeCloud{}).login(testLogger()), store, testLogger())

	if !errors.Is(err, errRename) || !strings.Contains(err.Error(), tokenFileAdvice) {
		t.Errorf("openLoginTokens() error = %v, want the failed save with the advice", err)
	}
}

var errRename = errors.New("device or resource busy")

type renameFails struct{ stateFile }

func (renameFails) Save(tokenState) error { return errRename }

func TestOpenLoginTokens_WithoutTokenFile(t *testing.T) {
	cfg := LoginConfig{User: testUser, Password: testPassword, Serial: testSerial}
	_, err := OpenLoginTokens(t.Context(), cfg, testLogger())
	if err == nil || !strings.Contains(err.Error(), tokenFileAdvice) {
		t.Errorf("OpenLoginTokens() error = %v, want the advice on the config keys", err)
	}
}

// A state directory that is not kept, as in a Kubernetes pod without a
// volume, shows as a start without a file every time.
func TestOpenLoginTokens_CreatesTheFileAndSaysSo(t *testing.T) {
	path := tokenFilePath(t)
	cfg := LoginConfig{User: testUser, Password: testPassword, Serial: testSerial, TokenFile: path}
	logger, logged := capturedLogger()

	for start, wantWarnings := range []int{1, 1, 1} {
		if _, err := OpenLoginTokens(t.Context(), cfg, logger); err != nil {
			t.Fatalf("OpenLoginTokens() error: %v", err)
		}
		if got := logged.count("level=WARN msg=\"no stored Enphase token"); got != wantWarnings {
			t.Errorf("warnings after start %d = %d, want %d", start+1, got, wantWarnings)
		}
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("token file after the start: %v, %v, want one with mode 0600", info, err)
	}
}

// A process that hangs with the lock must not stop the readings: the token
// that was read last is still good for the gateway.
func TestLoginTokens_HeldLockHandsOutTheLastToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud, path := owningCloud(t), tokenFilePath(t)
		logger, logged := capturedLogger()
		tokens := openStoredTokens(t, cloud, stateFile{path: path}, logger)
		token := mustToken(t, tokens)
		unlock, err := stateFile{path: path}.Lock(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()

		if got := mustToken(t, tokens); got != token || time.Since(started) != lockWait {
			t.Errorf("Token() with a held lock took %s, want the last token after %s", time.Since(started), lockWait)
		}
		if logged.count("level=WARN msg=\"enphase token file is locked") != 1 || logged.count(logFileUnusable) != 0 {
			t.Errorf("want one warning about the lock and no file error: %s", logged)
		}
		if strings.Contains(logged.String(), "Enphase.TokenFile") {
			t.Errorf("a held lock is no reason to change the configuration: %s", logged)
		}

		fresh := openLoginTokensError(t, cloud, path)
		if !errors.Is(fresh, errTokenFileLocked) || errors.Is(fresh, errTokenFile) {
			t.Errorf("start with a held lock: error = %v, want the held lock", fresh)
		}
		if err = unlock(); err != nil {
			t.Fatal(err)
		}
		mustToken(t, tokens)
		assertLogins(t, cloud, 1)
	})
}

func openLoginTokensError(t *testing.T, cloud *fakeCloud, path string) error {
	t.Helper()
	_, err := openLoginTokens(t.Context(), cloud.login(testLogger()), stateFile{path: path}, testLogger())
	return err
}

// A state written while the clock was ten years ahead must not stop logins
// for ten years.
func TestLoginTokens_RepairsAStateFromAWrongClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud, path := owningCloud(t), tokenFilePath(t)
		tenYears := time.Now().AddDate(10, 0, 0)
		storeState(t, path, tokenState{
			Serial: testSerial,
			Login:  loginBudget{Attempts: -3, LastAttempt: tenYears, NextLoginAfter: tenYears},
		})
		tokens := openTestTokens(t, cloud, path)
		latest := time.Now().Add(maxLoginWait)

		assertUnavailable(t, tokens, messageNotBefore+" "+latest.UTC().Format(time.RFC3339))

		want := loginBudget{LastAttempt: time.Now(), NextLoginAfter: latest}
		stored := storedState(t, path).Login
		if stored.Attempts != 0 || !stored.LastAttempt.Equal(want.LastAttempt) ||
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

// A host without a clock battery boots in 1970 and gets the time later. A
// stored wait must survive that, however often the host reboots.
func TestLoginTokens_UntrustedClockKeepsTheStoredWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if clockTrusted(time.Now()) {
			t.Fatal("the test needs a clock before the floor to start with")
		}
		present := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		cloud, path := owningCloud(t), tokenFilePath(t)
		waiting := tokenState{
			Serial: testSerial,
			Login:  loginBudget{Attempts: 6, LastAttempt: present, NextLoginAfter: present.Add(time.Hour)},
		}
		storeState(t, path, waiting)

		for range 24 {
			assertUnavailable(t, openTestTokens(t, cloud, path), "system clock")
			time.Sleep(time.Hour)
		}
		if stored := storedState(t, path); stored != waiting {
			t.Errorf("stored state after a day on a wrong clock = %+v, want %+v untouched", stored, waiting)
		}
		assertLogins(t, cloud, 0)

		time.Sleep(time.Until(present.Add(time.Hour - time.Second)))
		assertUnavailable(t, openTestTokens(t, cloud, path), messageNotBefore)
		assertLogins(t, cloud, 0)
		time.Sleep(time.Second)
		mustToken(t, openTestTokens(t, cloud, path))
		assertLogins(t, cloud, 1)
	})
}

func TestLoginTokens_UntrustedClockStillHandsOutTheStoredToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		present := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		cloud, path := owningCloud(t), tokenFilePath(t)
		logger, logged := capturedLogger()
		held := tokenState{
			Serial:   testSerial,
			Token:    heldToken(t, signedToken(t, present, present.AddDate(1, 0, 0))),
			Obtained: present,
			Rejected: true,
			Login:    loginBudget{Attempts: 1, LastAttempt: present, NextLoginAfter: present.Add(time.Minute)},
		}
		storeState(t, path, held)
		tokens := openStoredTokens(t, cloud, stateFile{path: path}, logger)

		if got := mustToken(t, tokens); got != held.Token.Raw {
			t.Error("the stored token was not handed out")
		}
		tokens.Accepted(t.Context())
		tokens.Rejected(t.Context(), held.Token.Raw)

		if stored := storedState(t, path); !stored.equal(held) {
			t.Errorf("stored state on a wrong clock = %+v, want %+v untouched", stored, held)
		}
		if got := logged.count("system clock"); got != 2 {
			t.Errorf("logged the wrong clock %d times, want 2: %s", got, logged)
		}
		assertLogins(t, cloud, 0)
	})
}

func TestClockTrusted(t *testing.T) {
	for at, want := range map[time.Time]bool{
		time.Unix(0, 0): false,
		time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC):                 false,
		time.Date(2025, 12, 31, 23, 59, 59, 0, time.UTC):            false,
		time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC):                 true,
		time.Date(2040, 1, 1, 0, 0, 0, 0, time.FixedZone("", 3600)): true,
	} {
		if got := clockTrusted(at); got != want {
			t.Errorf("clockTrusted(%s) = %t, want %t", at, got, want)
		}
	}
}

func TestLoginTokens_RefreshesInTheLastQuarterOfAShortLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud := &fakeCloud{issue: func() string { return signedToken(t, time.Now(), time.Now().Add(10*time.Hour)) }}
		tokens := openTestTokens(t, cloud, tokenFilePath(t))
		first := mustToken(t, tokens)
		tokens.Accepted(t.Context())

		time.Sleep(7*time.Hour + 30*time.Minute - time.Second)
		if got := mustToken(t, tokens); got != first {
			t.Error("token replaced before the last quarter of its lifetime")
		}
		assertLogins(t, cloud, 1)

		time.Sleep(time.Second)
		if got := mustToken(t, tokens); got == first {
			t.Error("token not replaced in the last quarter of its lifetime")
		}
		assertLogins(t, cloud, 2)
	})
}

func TestLoginTokens_FailedRefreshKeepsTheValidToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud := &fakeCloud{issue: func() string { return signedToken(t, time.Now(), time.Now().Add(10*time.Hour)) }}
		logger, logged := capturedLogger()
		tokens := openStoredTokens(t, cloud, stateFile{path: tokenFilePath(t)}, logger)
		first := mustToken(t, tokens)
		tokens.Accepted(t.Context())
		cloud.set(func(c *fakeCloud) { c.loginStatus = http.StatusInternalServerError })

		time.Sleep(9 * time.Hour)
		for range 30 {
			if got := mustToken(t, tokens); got != first {
				t.Fatal("a failed refresh took the valid token away")
			}
			tokens.Accepted(t.Context())
			time.Sleep(time.Minute)
		}

		// Refresh logins at 0, 1, 3, 7 and 15 minutes into the refresh window.
		assertLogins(t, cloud, 1+5)
		if got := logged.count(logLoginFailed); got != 5 {
			t.Errorf("logged %d failed logins, want one line per attempt (5)", got)
		}

		time.Sleep(time.Hour)
		assertUnavailable(t, tokens, messageServerErr)
	})
}

// The gateway accepts the old token for the whole refresh window while the
// logins for a new one fail. That acceptance says nothing about those logins.
func TestLoginTokens_FailingRefreshKeepsBackingOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		lifetime := 100 * 24 * time.Hour
		cloud := &fakeCloud{issue: func() string { return signedToken(t, time.Now(), time.Now().Add(lifetime)) }}
		tokens := openStoredTokens(t, cloud, &memoryState{}, testLogger())
		mustToken(t, tokens)
		cloud.set(func(c *fakeCloud) { c.loginStatus = http.StatusInternalServerError })
		time.Sleep(lifetime * 9 / 10)

		for range 5 * 24 * 12 {
			mustToken(t, tokens)
			tokens.Accepted(t.Context())
			time.Sleep(5 * time.Minute)
		}

		// Day one: after 0, 5, 10, 15, 20, 35, 70, 135, 265, 525 and 1040
		// minutes. Then one a day.
		assertLogins(t, cloud, 1+11+4)
	})
}

func TestLoginTokens_RejectedTokenIsReplacedOnceThenBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud, path := owningCloud(t), tokenFilePath(t)
		tokens := openTestTokens(t, cloud, path)
		first := mustToken(t, tokens)
		time.Sleep(24 * time.Hour)
		tokens.Accepted(t.Context())

		tokens.Rejected(t.Context(), first)
		if stored := storedState(t, path); stored.Token.Raw != first || !stored.Rejected {
			t.Errorf("stored state after the rejection = %+v, want the marked token", stored)
		}
		second := mustToken(t, tokens)
		if stored := storedState(t, path); second == first || stored.Token.Raw != second || stored.Rejected {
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
		atPresent()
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
		time.Sleep(blockedBackoffBase)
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

func TestLoginTokens_RejectionOfAnOlderTokenIsIgnored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud, path := owningCloud(t), tokenFilePath(t)
		tokens := openTestTokens(t, cloud, path)
		current := mustToken(t, tokens)

		tokens.Rejected(t.Context(), "older-token")
		tokens.Rejected(t.Context(), "")

		if got := mustToken(t, tokens); got != current || storedState(t, path).Rejected {
			t.Error("the rejection of an older token marked the current one")
		}
		assertLogins(t, cloud, 1)
	})
}

func TestLoginTokens_DeferredLoginSurvivesARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud, file := failingCloud(), tokenFilePath(t)
		assertUnavailable(t, openTestTokens(t, cloud, file), messageServerErr)
		assertUnavailable(t, openTestTokens(t, cloud, file), messageNotBefore)
		assertLogins(t, cloud, 1)

		time.Sleep(time.Minute)
		assertUnavailable(t, openTestTokens(t, cloud, file), messageServerErr)
		assertUnavailable(t, openTestTokens(t, cloud, file), messageNotBefore)
		time.Sleep(2*time.Minute - time.Second)
		assertUnavailable(t, openTestTokens(t, cloud, file), messageNotBefore)
		assertLogins(t, cloud, 2)
	})
}

func TestLoginTokens_BlockedLoginSaysWhenTheNextAttemptIs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		tokens := openTestTokens(t, blockedCloud(), tokenFilePath(t))
		next := time.Now().Add(blockedBackoffBase).UTC().Format(time.RFC3339)

		assertUnavailable(t, tokens, messageBlocked+" (HTTP 406 on login); "+messageNotBefore+" "+next)
		assertUnavailable(t, tokens, messageBlocked+" (HTTP 406 on login); "+messageNotBefore+" "+next)
	})
}

// The first request after a block comes 6 hours later, then 12, then one a day.
func TestLoginTokens_BlockedLoginWaitsLong(t *testing.T) {
	tests := map[string]*fakeCloud{
		"406 on the login":         {loginStatus: http.StatusNotAcceptable},
		"429 on the login":         {loginStatus: http.StatusTooManyRequests},
		"429 on the token request": {tokenStatus: http.StatusTooManyRequests},
	}
	for name, cloud := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				atPresent()
				cloud.issue = func() string { return yearToken(t) }
				tokens := openTestTokens(t, cloud, tokenFilePath(t))

				attempts := attemptTimes(t, cloud, tokens, 72*time.Hour)

				want := []time.Duration{0, 6 * time.Hour, 18 * time.Hour, 42 * time.Hour, 66 * time.Hour}
				if !slices.Equal(attempts, want) {
					t.Errorf("attempts after %v, want %v", attempts, want)
				}
			})
		})
	}
}

// attemptTimes polls for a token every minute and returns when a login went out.
func attemptTimes(t *testing.T, cloud *fakeCloud, tokens *LoginTokens, period time.Duration) []time.Duration {
	t.Helper()
	started := time.Now()
	var attempts []time.Duration
	for time.Since(started) < period {
		before := cloud.loginCount()
		assertUnavailable(t, tokens, messageNotBefore)
		if cloud.loginCount() != before {
			attempts = append(attempts, time.Since(started))
		}
		time.Sleep(time.Minute)
	}
	return attempts
}

func TestLoginTokens_HonoursRetryAfter(t *testing.T) {
	tests := []struct {
		name   string
		status int
		header string
		want   time.Duration
	}{
		{"server error", http.StatusServiceUnavailable, "3600", time.Hour},
		{"block with a shorter Retry-After", http.StatusTooManyRequests, "3600", blockedBackoffBase},
		{"block with a longer Retry-After", http.StatusTooManyRequests, "43200", 12 * time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				atPresent()
				cloud := &fakeCloud{loginStatus: tt.status, retryAfter: tt.header}
				tokens := openTestTokens(t, cloud, tokenFilePath(t))
				assertUnavailable(t, tokens, messageNotBefore)

				time.Sleep(tt.want - time.Second)
				assertUnavailable(t, tokens, messageNotBefore)
				assertLogins(t, cloud, 1)

				time.Sleep(time.Second)
				assertUnavailable(t, tokens, messageNotBefore)
				assertLogins(t, cloud, 2)
			})
		})
	}
}

// A gateway that accepts a new token once must not clear the backoff.
func TestLoginTokens_BackoffClearsAfterADayOfAcceptedTokens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud, path := failingCloud(), tokenFilePath(t)
		cloud.issue = func() string { return yearToken(t) }
		tokens := openTestTokens(t, cloud, path)
		for range 4 {
			assertUnavailable(t, tokens, messageServerErr)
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
			if got := storedState(t, path).Login.Attempts; got != step.wantFailures {
				t.Errorf("failures %s later = %d, want %d", step.wait, got, step.wantFailures)
			}
		}
		assertLogins(t, cloud, 5)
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
				atPresent()
				cloud := &fakeCloud{issue: issue}
				tokens := openTestTokens(t, cloud, tokenFilePath(t))
				assertUnavailable(t, tokens, "enphase token request")
				assertUnavailable(t, tokens, messageNotBefore)
				assertLogins(t, cloud, 1)
			})
		})
	}
}

// A refresh that cannot be recorded is not sent. That must not stay silent
// until the token expires.
func TestLoginTokens_NoLoginWhenTheAttemptCannotBeRecorded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		diskFull := errors.New("no space left on device")
		cloud := &fakeCloud{issue: func() string { return signedToken(t, time.Now(), time.Now().Add(10*time.Hour)) }}
		logger, logged := capturedLogger()
		store := &memoryState{}
		tokens := openStoredTokens(t, cloud, store, logger)
		token := mustToken(t, tokens)
		store.failNextSaves(diskFull)

		time.Sleep(9 * time.Hour)
		for range 3 {
			if got := mustToken(t, tokens); got != token {
				t.Fatal("the valid token was not handed out")
			}
			time.Sleep(time.Minute)
		}
		if got := logged.count(logFileUnusable); got != 3 {
			t.Errorf("logged %d refreshes that could not happen, want 3: %s", got, logged)
		}

		time.Sleep(time.Hour)
		_, err := tokens.Token(t.Context())
		if !errors.Is(err, domain.ErrDeviceUnavailable) || !errors.Is(err, diskFull) {
			t.Errorf("Token() error = %v, want an unavailable error that wraps the save error", err)
		}
		assertLogins(t, cloud, 1)
	})
}

// The file is the only state. While it cannot be read, the token that was
// read last is still good for the gateway, and no login is sent.
func TestLoginTokens_UnreadableFileHandsOutTheLastToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		ioError := errors.New("input/output error")
		cloud := &fakeCloud{issue: func() string { return signedToken(t, time.Now(), time.Now().Add(10*time.Hour)) }}
		logger, logged := capturedLogger()
		store := &memoryState{}
		tokens := openStoredTokens(t, cloud, store, logger)
		token := mustToken(t, tokens)
		store.failLoads(ioError)

		for range 3 {
			time.Sleep(3 * time.Hour)
			if got := mustToken(t, tokens); got != token {
				t.Fatal("the last token was not handed out")
			}
			tokens.Accepted(t.Context())
		}
		if got := logged.count(logFileUnusable); got != 3 {
			t.Errorf("logged %d unreadable files, want 3: %s", got, logged)
		}

		time.Sleep(time.Hour)
		_, err := tokens.Token(t.Context())
		if !errors.Is(err, domain.ErrDeviceUnavailable) || !errors.Is(err, ioError) {
			t.Errorf("Token() error after the expiry = %v, want an unavailable error that wraps the read error", err)
		}
		assertLogins(t, cloud, 1)
	})
}

// The attempt is on record, the token is not: the next poll finds no token in
// the file. It must not answer that with another login.
func TestLoginTokens_TokenThatCannotBeSavedCostsNoSecondLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		logger, logged := capturedLogger()
		cloud := owningCloud(t)
		store := &memoryState{failFrom: 3, saveErr: errors.New("no space left on device")}
		tokens := openStoredTokens(t, cloud, store, logger)

		token := mustToken(t, tokens)

		if got := logged.count(logFileUnusable); got != 1 {
			t.Errorf("logged %d save failures, want 1", got)
		}
		assertNoSecret(t, "log", logged.String(), token)
		assertUnavailable(t, tokens, messageNotBefore)
		assertLogins(t, cloud, 1)
	})
}

func TestLoginTokens_ConcurrentCallersShareOneLogin(t *testing.T) {
	cloud, path := owningCloud(t), tokenFilePath(t)

	var callers sync.WaitGroup
	for range 4 {
		tokens := openTestTokens(t, cloud, path)
		for range 2 {
			callers.Go(func() {
				if _, err := tokens.Token(t.Context()); err != nil {
					t.Errorf("Token() error: %v", err)
				}
				tokens.Accepted(t.Context())
			})
		}
	}
	callers.Wait()

	assertLogins(t, cloud, 1)
}

// A probe next to the service, or a second container, shares the file.
func TestLoginTokens_SecondProcessSeesWhatTheFirstStored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud, path := owningCloud(t), tokenFilePath(t)
		first, second := openTestTokens(t, cloud, path), openTestTokens(t, cloud, path)
		stale := mustToken(t, second)
		time.Sleep(48 * time.Hour)
		first.Rejected(t.Context(), stale)

		token := mustToken(t, first)
		second.Rejected(t.Context(), stale)
		second.Accepted(t.Context())

		if got := mustToken(t, second); got != token || got == stale {
			t.Error("the second process did not take over the new token")
		}
		if stored := storedState(t, path); stored.Token.Raw != token || stored.Rejected || stored.Login.Attempts != 2 {
			t.Errorf("stored state = %+v, want the new token, unmarked, after 2 logins", stored)
		}
		assertLogins(t, cloud, 2)
	})
}

func TestLoginTokens_SecondProcessSeesTheBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud, path := blockedCloud(), tokenFilePath(t)
		first, second := openTestTokens(t, cloud, path), openTestTokens(t, cloud, path)

		assertUnavailable(t, first, messageBlocked)
		assertUnavailable(t, second, messageNotBefore)
		assertLogins(t, cloud, 1)
	})
}

// An internet outage is no reason to back off for a day: no login reached
// Enphase.
func TestLoginTokens_UnsentLoginDoesNotCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		cloud, path := owningCloud(t), tokenFilePath(t)
		cloud.dialErr = &net.OpError{Op: dialOperation, Err: errors.New("network is unreachable")}
		tokens := openTestTokens(t, cloud, path)
		started := time.Now()

		for range 18 * 60 / 5 {
			assertUnavailable(t, tokens, "network is unreachable")
			time.Sleep(unsentWait)
		}
		want := loginBudget{NextLoginAfter: started.Add(18 * time.Hour)}
		if got := storedState(t, path).Login; got.Attempts != 0 || !got.NextLoginAfter.Equal(want.NextLoginAfter) ||
			!got.LastAttempt.IsZero() {
			t.Errorf("budget after the outage = %+v, want %+v", got, want)
		}

		cloud.set(func(c *fakeCloud) { c.dialErr = nil })
		mustToken(t, tokens)
		assertLogins(t, cloud, 1)
	})
}

// Enlighten has counted the login when the request to Entrez finds no
// connection. Treating that as not sent would repeat it every 5 minutes.
func TestLoginTokens_ConnectionFailureAfterTheLoginCounts(t *testing.T) {
	tests := map[string]error{
		"name does not resolve": &net.DNSError{Err: "no such host", Name: "entrez.enphaseenergy.com", IsNotFound: true},
		"dial fails":            &net.OpError{Op: dialOperation, Err: errors.New("connection refused")},
	}
	for name, dialErr := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				atPresent()
				cloud := owningCloud(t)
				cloud.dialErr, cloud.dialErrPath = dialErr, testTokensPath
				tokens := openStoredTokens(t, cloud, &memoryState{}, testLogger())

				for range 24 * 60 {
					assertUnavailable(t, tokens, messageNotBefore)
					time.Sleep(time.Minute)
				}

				// After 0, 1, 3, 7, ... 1023 minutes.
				assertLogins(t, cloud, 11)
			})
		})
	}
}

// A login that Enphase accepted and never answered may have counted there.
func TestLoginTokens_HangingLoginCountsAsOneAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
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
		if got := storedState(t, path).Login.Attempts; got != 1 {
			t.Errorf("failures = %d, want 1", got)
		}
	})
}

func TestLoginTokens_NoSecretInLogsOrErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		issued := yearToken(t)
		cloud := &fakeCloud{issue: func() string { return issued }}
		logger, logged := capturedLogger()
		tokens := openStoredTokens(t, cloud, stateFile{path: tokenFilePath(t)}, logger)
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

// An owner token lives 180 days. Its refresh starts 30 days before the expiry,
// so that a login that fails can be repaired in time. While Enphase blocks
// the login for all of those days, the token stays in use and the logins
// follow the budget.
func TestLoginTokens_BlockedRefreshOfAnOwnerToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		atPresent()
		const lifetime = 180 * 24 * time.Hour
		cloud := &fakeCloud{issue: func() string { return signedToken(t, time.Now(), time.Now().Add(lifetime)) }}
		tokens := openStoredTokens(t, cloud, &memoryState{}, testLogger())
		token := mustToken(t, tokens)
		cloud.set(func(c *fakeCloud) { c.loginStatus = http.StatusNotAcceptable })

		time.Sleep(lifetime - maxRefreshWindow - time.Second)
		mustToken(t, tokens)
		assertLogins(t, cloud, 1)
		time.Sleep(time.Second)

		for range maxRefreshWindow / (5 * time.Minute) {
			if got := mustToken(t, tokens); got != token {
				t.Fatal("the valid token was not handed out during the failing refresh")
			}
			tokens.Accepted(t.Context())
			time.Sleep(5 * time.Minute)
		}

		// After 0, 6 and 18 hours, then every 24 hours.
		assertLogins(t, cloud, 1+32)
		assertUnavailable(t, tokens, messageBlocked)
	})
}
