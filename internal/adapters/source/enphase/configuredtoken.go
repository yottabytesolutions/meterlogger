package enphase

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

const (
	configuredTokenExpiryWarning = 30 * 24 * time.Hour
	expiryWarningInterval        = 24 * time.Hour
)

// ConfiguredToken supplies the token from Enphase.Token. Enphase is never
// contacted. A rejection by the gateway changes nothing: the token is all
// there is, and the gateway may accept it again. Only expiry is final, so
// that error does not wrap domain.ErrDeviceUnavailable.
//
// Nothing replaces this token, so its last 30 days are announced at startup
// and then once a day.
type ConfiguredToken struct {
	token  gatewayToken
	logger *slog.Logger

	mu         sync.Mutex
	lastWarned time.Time
}

func NewConfiguredToken(ctx context.Context, raw string, logger *slog.Logger) (*ConfiguredToken, error) {
	token, err := parseGatewayToken(raw, time.Time{})
	if err != nil {
		return nil, fmt.Errorf("Enphase.Token: %w", err)
	}
	configured := &ConfiguredToken{token: token, logger: logger}
	now := time.Now()
	if token.expired(now) {
		return nil, expiredConfiguredToken(token)
	}
	configured.warnWhenExpiring(ctx, now)
	return configured, nil
}

func (c *ConfiguredToken) Token(ctx context.Context) (string, error) {
	now := time.Now()
	if c.token.expired(now) {
		return "", expiredConfiguredToken(c.token)
	}
	c.warnWhenExpiring(ctx, now)
	return c.token.Raw, nil
}

func (c *ConfiguredToken) Rejected(ctx context.Context, _ string) {
	c.logger.WarnContext(ctx, "the gateway rejected Enphase.Token; configure a new token if this continues")
}

func (c *ConfiguredToken) Accepted(context.Context) {}

func (c *ConfiguredToken) warnWhenExpiring(ctx context.Context, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.token.expired(now.Add(configuredTokenExpiryWarning)) || now.Sub(c.lastWarned) < expiryWarningInterval {
		return
	}
	c.lastWarned = now
	c.logger.WarnContext(ctx, "Enphase.Token expires soon; configure a new token in time",
		slog.String("validUntil", c.token.validUntil()))
}

func expiredConfiguredToken(token gatewayToken) error {
	return fmt.Errorf("Enphase.Token expired on %s; configure a new token", token.validUntil())
}
