package enphase

import (
	"errors"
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

func openTestTokens(t *testing.T, cloud *fakeCloud, tokenFile string) *LoginTokens {
	t.Helper()
	tokens, err := openLoginTokens(cloud.login(testLogger()), tokenFile, testLogger())
	if err != nil {
		t.Fatalf("openLoginTokens() error: %v", err)
	}
	return tokens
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

func TestLoginTokens_WithoutFileEveryStartLogsIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud := owningCloud(t)
		logger, logged := capturedLogger()
		for range 2 {
			tokens, err := openLoginTokens(cloud.login(logger), "", logger)
			if err != nil {
				t.Fatalf("openLoginTokens() error: %v", err)
			}
			mustToken(t, tokens)
			mustToken(t, tokens)
		}
		assertLogins(t, cloud, 2)
		if got := logged.count("Enphase.TokenFile is not set"); got != 2 {
			t.Errorf("warned %d times about the missing token file, want once per start", got)
		}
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
		stored, err := stateFile{path: path}.Load()
		if err != nil || stored.Serial != testSerial || stored.Token != token || stored.Login.Failures != 1 {
			t.Errorf("stored state = %+v, %v, want the new token for %s", stored, err, testSerial)
		}
	})
}

func TestOpenLoginTokens_UnusableFile(t *testing.T) {
	corrupt, badToken := tokenFilePath(t), tokenFilePath(t)
	if err := os.WriteFile(corrupt, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (stateFile{path: badToken}).Save(tokenState{Serial: testSerial, Token: "s3cret"}); err != nil {
		t.Fatal(err)
	}
	missingDir := filepath.Join(t.TempDir(), "missing", "enphase.json")

	for name, path := range map[string]string{
		"corrupt file": corrupt, "unreadable token": badToken, "missing directory": missingDir,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := openLoginTokens((&fakeCloud{}).login(testLogger()), path, testLogger())
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("openLoginTokens() error = %v, want one that names %s", err, path)
			}
			assertNoSecret(t, "error", err.Error(), "s3cret")
		})
	}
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
		tokens, err := openLoginTokens(cloud.login(logger), tokenFilePath(t), logger)
		if err != nil {
			t.Fatal(err)
		}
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

		// Refresh logins at 0, 1, 3, 7 and 15 minutes into the refresh window.
		assertLogins(t, cloud, 1+5)
		if got := logged.count(logLoginFailed); got != 5 {
			t.Errorf("logged %d failed logins, want one line per attempt (5)", got)
		}

		time.Sleep(time.Hour)
		assertUnavailable(t, tokens, messageBlocked)
	})
}

func TestLoginTokens_RejectedTokenIsReplacedOnceThenBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, path := owningCloud(t), tokenFilePath(t)
		tokens := openTestTokens(t, cloud, path)
		first := mustToken(t, tokens)
		tokens.Accepted(t.Context())
		time.Sleep(24 * time.Hour)

		tokens.Rejected(t.Context(), first)
		if stored, err := (stateFile{path: path}).Load(); err != nil || stored.Token != "" {
			t.Errorf("stored state after the rejection = %+v, %v, want no token", stored, err)
		}
		second := mustToken(t, tokens)
		assertLogins(t, cloud, 2)

		tokens.Rejected(t.Context(), second)
		assertUnavailable(t, tokens, messageNotBefore)
		time.Sleep(time.Minute - time.Second)
		assertUnavailable(t, tokens, messageNotBefore)
		assertLogins(t, cloud, 2)

		time.Sleep(time.Second)
		third := mustToken(t, tokens)
		assertLogins(t, cloud, 3)
		tokens.Rejected(t.Context(), third)
		time.Sleep(2*time.Minute - time.Second)
		assertUnavailable(t, tokens, messageNotBefore)
		assertLogins(t, cloud, 3)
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

func TestLoginTokens_AcceptedTokenClearsTheBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cloud, path := blockedCloud(), tokenFilePath(t)
		cloud.issue = func() string { return yearToken(t) }
		tokens := openTestTokens(t, cloud, path)
		for range 4 {
			assertUnavailable(t, tokens, messageBlocked)
			time.Sleep(time.Hour)
		}
		cloud.set(func(c *fakeCloud) { c.loginStatus = http.StatusOK })
		token := mustToken(t, tokens)

		tokens.Accepted(t.Context())

		stored, err := stateFile{path: path}.Load()
		if err != nil || stored.Login.Failures != 0 || stored.Token != token {
			t.Errorf("stored state = %+v, %v, want the token and no failures", stored, err)
		}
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

type failingStore struct{ err error }

func (f failingStore) Save(tokenState) error { return f.err }

func TestLoginTokens_NoLoginWhenTheAttemptCannotBeRecorded(t *testing.T) {
	diskFull := errors.New("no space left on device")
	cloud := owningCloud(t)
	tokens, err := newLoginTokens(cloud.login(testLogger()), failingStore{diskFull}, tokenState{}, testLogger())
	if err != nil {
		t.Fatal(err)
	}

	_, err = tokens.Token(t.Context())

	if !errors.Is(err, domain.ErrDeviceUnavailable) || !errors.Is(err, diskFull) {
		t.Errorf("Token() error = %v, want an unavailable error that wraps the save error", err)
	}
	assertLogins(t, cloud, 0)
}

type flakyStore struct {
	saves int
	err   error
}

func (f *flakyStore) Save(tokenState) error {
	f.saves++
	if f.saves > 1 {
		return f.err
	}
	return nil
}

func TestLoginTokens_KeepsTheTokenWhenSavingItFails(t *testing.T) {
	logger, logged := capturedLogger()
	cloud := owningCloud(t)
	store := &flakyStore{err: errors.New("no space left on device")}
	tokens, err := newLoginTokens(cloud.login(logger), store, tokenState{}, logger)
	if err != nil {
		t.Fatal(err)
	}

	token := mustToken(t, tokens)
	tokens.Accepted(t.Context())
	tokens.Rejected(t.Context(), token)

	if got := logged.count("failed to save the enphase token file"); got != 3 {
		t.Errorf("logged %d save failures, want 3", got)
	}
	assertNoSecret(t, "log", logged.String(), token)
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
		tokens, err := openLoginTokens(cloud.login(logger), tokenFilePath(t), logger)
		if err != nil {
			t.Fatal(err)
		}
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
