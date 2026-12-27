package enphase

import (
	"errors"
	"net/http"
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

				_, err := NewConfiguredToken(raw, logger)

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
	_, err := NewConfiguredToken("s3cret-value", testLogger())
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
		token, err := NewConfiguredToken(raw, testLogger())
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
// This test shows what happens instead when the gateway rejects it.
func TestConfiguredToken_RejectedByTheGateway(t *testing.T) {
	raw := yearToken(t)
	token, err := NewConfiguredToken(raw, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	queries := 0
	reader := NewEnvoyReader(Config{EnvoyURL: testEnvoyURL, Serial: testSerial}, token, testLogger())
	reader.gateway.http = &http.Client{Transport: handlerTransport{
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			queries++
			if r.Host != "envoy.test" || r.Header.Get("Authorization") != "Bearer "+raw {
				t.Errorf("unexpected request to %s", r.Host)
			}
			w.WriteHeader(http.StatusUnauthorized)
		}),
	}}

	_, err = reader.ReadSolarData(t.Context())
	if !errors.Is(err, domain.ErrDeviceUnavailable) || !errors.Is(err, errTokenRejected) {
		t.Fatalf("first read: error = %v, want the rejection", err)
	}
	for range 3 {
		_, err = reader.ReadSolarData(t.Context())
		assertPermanent(t, err, "rejected "+tokenConfigKey)
		assertNoSecret(t, "error", err.Error(), raw)
	}
	if queries != 1 {
		t.Errorf("the gateway was queried %d times, want once", queries)
	}
}
