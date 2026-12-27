package enphase

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

const configuredTokenExpiryWarning = 30 * 24 * time.Hour

// ConfiguredToken supplies the token from Enphase.Token. Enphase is never
// contacted. A rejection by the gateway changes nothing: the token is all
// there is, and the gateway may accept it again. Only expiry is final, so
// that error does not wrap domain.ErrDeviceUnavailable.
type ConfiguredToken struct {
	token  gatewayToken
	logger *slog.Logger
}

func NewConfiguredToken(raw string, logger *slog.Logger) (*ConfiguredToken, error) {
	token, err := parseGatewayToken(raw, time.Time{})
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
	return &ConfiguredToken{token: token, logger: logger}, nil
}

func (c *ConfiguredToken) Token(context.Context) (string, error) {
	if c.token.expired(time.Now()) {
		return "", expiredConfiguredToken(c.token)
	}
	return c.token.raw, nil
}

func (c *ConfiguredToken) Rejected(ctx context.Context, _ string) {
	c.logger.WarnContext(ctx, "the gateway rejected Enphase.Token; configure a new token if this continues")
}

func (c *ConfiguredToken) Accepted(context.Context) {}

func expiredConfiguredToken(token gatewayToken) error {
	return fmt.Errorf("Enphase.Token expired on %s; configure a new token", token.validUntil())
}
