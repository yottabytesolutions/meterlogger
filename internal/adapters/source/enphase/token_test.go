package enphase

import (
	"strings"
	"testing"
	"time"
)

func TestParseGatewayToken(t *testing.T) {
	issued := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	expires := issued.AddDate(1, 0, 0)

	token, err := parseGatewayToken(" "+signedToken(t, issued, expires)+"\n", issued.Add(time.Hour))
	if err != nil {
		t.Fatalf("parseGatewayToken() error: %v", err)
	}
	if !token.IssuedAt.Equal(issued) || !token.ExpiresAt.Equal(expires) {
		t.Errorf("token = issued %s, expires %s, want %s and %s", token.IssuedAt, token.ExpiresAt, issued, expires)
	}
	if strings.TrimSpace(token.Raw) != token.Raw {
		t.Errorf("raw token keeps surrounding whitespace: %q", token.Raw)
	}
}

// A token that does not say when it was issued has the lifetime that was left
// when it was obtained. Even a short one is then not due for a refresh at once.
func TestParseGatewayToken_ObtainedStandsInForTheIssueTime(t *testing.T) {
	obtained := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	token, err := parseGatewayToken(signedToken(t, time.Time{}, obtained.Add(30*time.Minute)), obtained)

	if err != nil || !token.IssuedAt.Equal(obtained) {
		t.Fatalf("token = %+v, %v, want it issued at %s", token.IssuedAt, err, obtained)
	}
	if token.refreshDue(obtained) || token.refreshDue(obtained.Add(22*time.Minute+29*time.Second)) {
		t.Error("refresh is due before the last quarter of 30 minutes")
	}
	if !token.refreshDue(obtained.Add(22*time.Minute + 30*time.Second)) {
		t.Error("refresh is not due in the last quarter of 30 minutes")
	}
}

func TestParseGatewayToken_ErrorDoesNotQuoteTheToken(t *testing.T) {
	for _, raw := range []string{"", "s3cret-value", "s3cret.value.here", "eyJhbGciOiJIUzI1NiJ9.s3cret-value.sig"} {
		_, err := parseGatewayToken(raw, time.Time{})
		if err == nil {
			t.Errorf("parseGatewayToken(%q): want an error", raw)
			continue
		}
		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("error quotes the token: %v", err)
		}
	}
}

func TestGatewayToken_Lifetime(t *testing.T) {
	const day = 24 * time.Hour
	issued := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name        string
		token       gatewayToken
		after       time.Duration
		wantUsable  bool
		wantRefresh bool
	}{
		{"no token", gatewayToken{}, 0, false, false},
		{"fresh", gatewayToken{Raw: "t", IssuedAt: issued, ExpiresAt: issued.Add(10 * time.Hour)}, 0, true, false},
		{
			"just before the last quarter",
			gatewayToken{Raw: "t", IssuedAt: issued, ExpiresAt: issued.Add(10 * time.Hour)},
			7*time.Hour + 30*time.Minute - time.Second, true, false,
		},
		{
			"in the last quarter",
			gatewayToken{Raw: "t", IssuedAt: issued, ExpiresAt: issued.Add(10 * time.Hour)},
			7*time.Hour + 30*time.Minute, true, true,
		},
		{
			"owner token, just over 30 days left",
			gatewayToken{Raw: "t", IssuedAt: issued, ExpiresAt: issued.Add(180 * day)},
			150*day - time.Second, true, false,
		},
		{
			"owner token, 30 days left",
			gatewayToken{Raw: "t", IssuedAt: issued, ExpiresAt: issued.Add(180 * day)},
			150 * day, true, true,
		},
		{
			"year token, 30 days left",
			gatewayToken{Raw: "t", IssuedAt: issued, ExpiresAt: issued.Add(365 * day)},
			335 * day, true, true,
		},
		{
			"120 day token, just over a quarter left",
			gatewayToken{Raw: "t", IssuedAt: issued, ExpiresAt: issued.Add(120 * day)},
			90*day - time.Second, true, false,
		},
		{
			"installer token, 3 hours left",
			gatewayToken{Raw: "t", IssuedAt: issued, ExpiresAt: issued.Add(12 * time.Hour)},
			9 * time.Hour, true, true,
		},
		{
			"expired",
			gatewayToken{Raw: "t", IssuedAt: issued, ExpiresAt: issued.Add(10 * time.Hour)},
			10 * time.Hour, false, true,
		},
		{
			"unknown issue time, a second left",
			gatewayToken{Raw: "t", ExpiresAt: issued.Add(10 * time.Hour)},
			10*time.Hour - time.Second, true, false,
		},
		{
			"issue time after the expiry",
			gatewayToken{Raw: "t", IssuedAt: issued.Add(20 * time.Hour), ExpiresAt: issued.Add(10 * time.Hour)},
			10*time.Hour - time.Second, true, false,
		},
		{"no expiry", gatewayToken{Raw: "t", IssuedAt: issued}, 100 * 365 * 24 * time.Hour, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := issued.Add(tt.after)
			if got := tt.token.usable(now); got != tt.wantUsable {
				t.Errorf("usable() = %t, want %t", got, tt.wantUsable)
			}
			if got := tt.token.refreshDue(now); got != tt.wantRefresh {
				t.Errorf("refreshDue() = %t, want %t", got, tt.wantRefresh)
			}
		})
	}
}

func TestGatewayToken_ValidUntil(t *testing.T) {
	expires := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := (gatewayToken{ExpiresAt: expires}).validUntil(); got != "2027-01-01T00:00:00Z" {
		t.Errorf("validUntil() = %q", got)
	}
	if got := (gatewayToken{}).validUntil(); got != "never expires" {
		t.Errorf("validUntil() without an expiry = %q", got)
	}
}
