package enphase

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const tokenConfigKey = "Enphase.Token" //nolint:gosec // G101: a configuration key, not a credential

func TestNewConfiguredToken(t *testing.T) {
	const day = 24 * time.Hour
	tests := []struct {
		name      string
		expiresIn time.Duration
		wantError bool
		wantWarn  bool
	}{
		{"year token", 365 * day, false, false},
		{"no expiry", 0, false, false},
		{"31 days left", 31 * day, false, false},
		{"29 days left", 29 * day, false, true},
		{"expired", -time.Minute, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				logger, logged := capturedLogger()
				raw := signedToken(t, time.Time{}, time.Time{})
				if tt.expiresIn != 0 {
					raw = signedToken(t, time.Time{}, time.Now().Add(tt.expiresIn))
				}

				_, err := NewConfiguredToken(t.Context(), raw, logger)

				if (err != nil) != tt.wantError {
					t.Fatalf("NewConfiguredToken() error = %v, want an error: %t", err, tt.wantError)
				}
				if err != nil {
					assertPermanent(t, err, tokenConfigKey+" expired on")
					assertNoSecret(t, "error", err.Error(), raw)
				}
				if warned := logged.count("expires soon") == 1; warned != tt.wantWarn {
					t.Errorf("warned = %t, want %t: %s", warned, tt.wantWarn, logged)
				}
				assertNoSecret(t, "log", logged.String(), raw)
			})
		})
	}
}

func TestNewConfiguredToken_Unreadable(t *testing.T) {
	_, err := NewConfiguredToken(t.Context(), "s3cret-value", testLogger())
	assertPermanent(t, err, tokenConfigKey)
	assertNoSecret(t, "error", err.Error(), "s3cret-value")
}

func assertPermanent(t *testing.T, err error, wantMessage string) {
	t.Helper()
	if err == nil || errors.Is(err, domain.ErrDeviceUnavailable) || !strings.Contains(err.Error(), wantMessage) {
		t.Errorf("error = %v, want a permanent error with %q", err, wantMessage)
	}
}

func TestConfiguredToken_ExpiresWhileRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw := signedToken(t, time.Now(), time.Now().Add(48*time.Hour))
		token, err := NewConfiguredToken(t.Context(), raw, testLogger())
		if err != nil {
			t.Fatal(err)
		}
		token.Accepted(t.Context())

		time.Sleep(48*time.Hour - time.Second)
		if got, tokenErr := token.Token(t.Context()); tokenErr != nil || got != raw {
			t.Fatalf("Token() = %q, %v, want the configured token", got, tokenErr)
		}

		time.Sleep(time.Second)
		_, err = token.Token(t.Context())
		assertPermanent(t, err, tokenConfigKey+" expired on")
		assertNoSecret(t, "error", err.Error(), raw)
	})
}

// A configured token has no way to reach Enphase: the type holds no client.
// A gateway that rejects it is polled again, since it may accept it later.
func TestConfiguredToken_RejectedByTheGateway(t *testing.T) {
	raw := yearToken(t)
	logger, logged := capturedLogger()
	token, err := NewConfiguredToken(t.Context(), raw, logger)
	if err != nil {
		t.Fatal(err)
	}
	rejecting := true
	reader := testReader(token, fakeEnvoy{accept: func(got string) bool { return got == raw && !rejecting }})

	for range 2 * 5 {
		_, err = reader.ReadSolarData(t.Context())
		if !errors.Is(err, domain.ErrDeviceUnavailable) || !errors.Is(err, errTokenRejected) {
			t.Fatalf("error = %v, want the rejection as an unavailable gateway", err)
		}
		assertNoSecret(t, "error", err.Error(), raw)
	}
	if got := logged.count("the gateway rejected " + tokenConfigKey); got != 10 {
		t.Errorf("logged %d rejections, want 10", got)
	}
	assertNoSecret(t, "log", logged.String(), raw)

	rejecting = false
	if _, err = reader.ReadSolarData(t.Context()); err != nil {
		t.Errorf("read after the gateway accepts the token again: %v", err)
	}
}

// Nothing replaces a configured token, so its end must not pass unnoticed in
// a process that started long before.
func TestConfiguredToken_WarnsOnceADayInItsLastThirtyDays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const day = 24 * time.Hour
		expires := time.Now().Add(40 * day)
		raw := signedToken(t, time.Now(), expires)
		logger, logged := capturedLogger()
		token, err := NewConfiguredToken(t.Context(), raw, logger)
		if err != nil {
			t.Fatal(err)
		}
		warnings := func() int { return logged.count("level=WARN msg=\"" + tokenConfigKey + " expires soon") }
		pollFor := func(period time.Duration) {
			for range period / time.Hour {
				if _, tokenErr := token.Token(t.Context()); tokenErr != nil {
					t.Fatalf("Token() error: %v", tokenErr)
				}
				time.Sleep(time.Hour)
			}
		}

		pollFor(10 * day)
		if got := warnings(); got != 0 {
			t.Fatalf("warned %d times with more than 30 days left, want 0", got)
		}
		pollFor(day)
		if got := warnings(); got != 1 {
			t.Fatalf("warned %d times on the first day of the last 30, want 1", got)
		}
		pollFor(29 * day)
		if got := warnings(); got != 30 {
			t.Errorf("warned %d times in the last 30 days, want 30", got)
		}
		if !strings.Contains(logged.String(), "validUntil="+expires.UTC().Format(time.RFC3339)) {
			t.Errorf("the warning does not say when the token expires: %s", logged)
		}
		assertNoSecret(t, "log", logged.String(), raw)
	})
}
