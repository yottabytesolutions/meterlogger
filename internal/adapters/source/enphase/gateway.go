package enphase

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const (
	productionDataPath = "/production.json?details=1"
	inventoryDataPath  = "/inventory.json"
	inverterDataPath   = "/api/v1/production/inverters"
	deviceDataPath     = "/ivp/pdm/device_data"

	httpClientTimeout     = 10 * time.Second
	maxEnvoyResponseBytes = 16 << 20

	// HTTP transport tuning. Envoy is a single host on the LAN, so a small pool
	// with a long idle timeout keeps the TCP/TLS connection alive across polls
	// and avoids re-resolving DNS and re-negotiating TLS on every read.
	httpIdleConnTimeout     = 10 * time.Minute
	httpMaxIdleConns        = 4
	httpMaxIdleConnsPerHost = 4
	httpDialTimeout         = 5 * time.Second
	httpDialKeepAlive       = 60 * time.Second
	httpTLSHandshakeTimeout = 5 * time.Second
	httpExpectContinue      = 1 * time.Second
)

var errTokenRejected = errors.New("the gateway rejected the token (HTTP 401)")

// gateway is the HTTP API of one Envoy on the local network.
type gateway struct {
	http    *http.Client
	baseURL string
	logger  *slog.Logger
}

func newGateway(baseURL string, logger *slog.Logger) gateway {
	return gateway{http: newGatewayHTTPClient(), baseURL: baseURL, logger: logger}
}

// newGatewayHTTPClient skips certificate verification: the Envoy serves a
// self-signed certificate. Only requests to the gateway may use this client.
func newGatewayHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   httpDialTimeout,
			KeepAlive: httpDialKeepAlive,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          httpMaxIdleConns,
		MaxIdleConnsPerHost:   httpMaxIdleConnsPerHost,
		IdleConnTimeout:       httpIdleConnTimeout,
		TLSHandshakeTimeout:   httpTLSHandshakeTimeout,
		ExpectContinueTimeout: httpExpectContinue,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec // G402: InsecureSkipVerify required for local Enphase Envoy device
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   httpClientTimeout,
	}
}

func (g gateway) get(ctx context.Context, path, token string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Add("Authorization", "Bearer "+token)

	response, err := g.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to send request: %w", domain.ErrDeviceUnavailable, err)
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			g.logger.ErrorContext(ctx, "Failed to close response body", slog.Any("error", closeErr))
		}
	}()

	body, err := io.ReadAll(io.LimitReader(response.Body, maxEnvoyResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: failed to read response body: %w", domain.ErrDeviceUnavailable, err)
	}
	if len(body) > maxEnvoyResponseBytes {
		return nil, fmt.Errorf("response exceeds %d bytes", maxEnvoyResponseBytes)
	}
	return body, statusError(response)
}

func statusError(response *http.Response) error {
	switch {
	case response.StatusCode == http.StatusOK:
		return nil
	case response.StatusCode == http.StatusUnauthorized:
		return errTokenRejected
	case response.StatusCode >= http.StatusInternalServerError:
		return fmt.Errorf("%w: status %s", domain.ErrDeviceUnavailable, response.Status)
	}
	return fmt.Errorf("unexpected status code. got=%d, want=%d", response.StatusCode, http.StatusOK)
}
