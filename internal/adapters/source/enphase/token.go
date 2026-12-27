package enphase

import (
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// The share of a token's lifetime that is left when a new one is requested.
const refreshLifetimeDivisor = 10

// gatewayToken is the JWT the Envoy accepts as a bearer token. The zero value
// means there is none. A zero expiresAt means it never expires.
type gatewayToken struct {
	raw       string
	issuedAt  time.Time
	expiresAt time.Time
}

// parseGatewayToken reads the claims without verifying the signature: only the
// gateway can judge the token. obtained stands in for a missing issue time.
// The parser error is left out because it can quote parts of the token.
func parseGatewayToken(raw string, obtained time.Time) (gatewayToken, error) {
	raw = strings.TrimSpace(raw)
	var claims jwt.RegisteredClaims
	if _, _, err := jwt.NewParser().ParseUnverified(raw, &claims); err != nil {
		return gatewayToken{}, errors.New("token is not a readable JWT")
	}
	token := gatewayToken{raw: raw, issuedAt: obtained, expiresAt: claimTime(claims.ExpiresAt)}
	if claims.IssuedAt != nil {
		token.issuedAt = claims.IssuedAt.Time
	}
	return token, nil
}

func claimTime(date *jwt.NumericDate) time.Time {
	if date == nil {
		return time.Time{}
	}
	return date.Time
}

func (t gatewayToken) usable(now time.Time) bool {
	return t.raw != "" && !t.expired(now)
}

func (t gatewayToken) expired(now time.Time) bool {
	return !t.expiresAt.IsZero() && !now.Before(t.expiresAt)
}

// refreshDue is true in the last tenth of the lifetime. A token with an
// unknown lifetime is used until it expires.
func (t gatewayToken) refreshDue(now time.Time) bool {
	return !t.expiresAt.IsZero() && !now.Before(t.expiresAt.Add(-t.refreshWindow()))
}

func (t gatewayToken) refreshWindow() time.Duration {
	if t.issuedAt.IsZero() || !t.issuedAt.Before(t.expiresAt) {
		return 0
	}
	return t.expiresAt.Sub(t.issuedAt) / refreshLifetimeDivisor
}

func (t gatewayToken) validUntil() string {
	if t.expiresAt.IsZero() {
		return "never expires"
	}
	return t.expiresAt.UTC().Format(time.RFC3339)
}
