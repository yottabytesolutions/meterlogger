package enphase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

const configuredTokenExpiryWarning = 30 * 24 * time.Hour

// ConfiguredToken supplies the token from Enphase.Token. Enphase is never
// contacted, so a token that expired or that the gateway rejects stays
// unusable until the configuration changes. Its errors therefore do not wrap
// domain.ErrDeviceUnavailable.
type ConfiguredToken struct {
	token gatewayToken

	mu       sync.Mutex
	rejected bool
}

func NewConfiguredToken(raw string, logger *slog.Logger) (*ConfiguredToken, error) {
	token, err := parseGatewayToken(raw)
	if err != nil {
		return nil, fmt.Errorf("Enphase.Token: %w", err)
	}
	now := time.Now()
	if token.expired(now) {
		return nil, expiredConfiguredToken(token)
	}
	if token.expired(now.Add(configuredTokenExpiryWarning)) {
		logger.Warn("Enphase.Token expires soon; replace it in time", slog.String("validUntil", token.validUntil()))
	}
	return &ConfiguredToken{token: token}, nil
}

func (c *ConfiguredToken) Token(context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rejected {
		return "", errors.New("the gateway rejected Enphase.Token; configure a new token")
	}
	if c.token.expired(time.Now()) {
		return "", expiredConfiguredToken(c.token)
	}
	return c.token.raw, nil
}

func (c *ConfiguredToken) Rejected(context.Context, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rejected = true
}

func (c *ConfiguredToken) Accepted(context.Context) {}

func expiredConfiguredToken(token gatewayToken) error {
	return fmt.Errorf("Enphase.Token expired on %s; configure a new token", token.validUntil())
}
