// Package apsystems implements the APsystems ECU solar reader. It scrapes the
// local web interface of Linux-based ECUs (verified on an ECU-3 with software
// V4.1), which has no per-inverter API and no authentication. Only the two
// read-only status pages are requested; the management pages are never touched.
package apsystems

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const (
	homePath     = "/index.php/home"
	realtimePath = "/index.php/realtimedata"

	// The ECU runs a small embedded web server, so requests are sequential on
	// one kept-alive connection.
	httpClientTimeout   = 10 * time.Second
	httpDialTimeout     = 5 * time.Second
	httpIdleConnTimeout = 10 * time.Minute

	// maxPageBytes bounds a page read. Real pages are around 10 KB.
	maxPageBytes = 1 << 20

	wattHoursPerKWh = 1000.0
)

// ECUReader implements domain.SolarReader for an APsystems ECU.
type ECUReader struct {
	baseURL string
	client  *http.Client
	logger  *slog.Logger
}

// NewECUReader creates a reader for the ECU web interface at baseURL, for
// example http://192.168.1.50.
func NewECUReader(baseURL string, logger *slog.Logger) *ECUReader {
	return &ECUReader{
		baseURL: strings.TrimRight(baseURL, "/"),
		logger:  logger,
		client: &http.Client{
			Timeout: httpClientTimeout,
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				DialContext:         (&net.Dialer{Timeout: httpDialTimeout}).DialContext,
				MaxIdleConnsPerHost: 1,
				IdleConnTimeout:     httpIdleConnTimeout,
			},
		},
	}
}

// ReadSolarData reads the system totals and the per-channel inverter
// table. After dark the ECU serves an empty table or placeholder rows; both
// yield a snapshot without inverters rather than an error.
func (r *ECUReader) ReadSolarData(ctx context.Context) (domain.SolarData, error) {
	homePage, err := r.fetch(ctx, homePath)
	if err != nil {
		return domain.SolarData{}, err
	}
	status, err := parseHome(homePage)
	if err != nil {
		return domain.SolarData{}, fmt.Errorf("parse %s: %w", homePath, err)
	}

	realtimePage, err := r.fetch(ctx, realtimePath)
	if err != nil {
		return domain.SolarData{}, err
	}
	inverters, err := parseRealtime(realtimePage, status.location)
	if err != nil {
		return domain.SolarData{}, fmt.Errorf("parse %s: %w", realtimePath, err)
	}

	r.logger.DebugContext(ctx, "read ECU status",
		slog.Int("invertersOnline", status.invertersOnline),
		slog.Int("channels", len(inverters)))
	return domain.SolarData{
		Gateway:      gateway(status.ecuID),
		ReadingTime:  time.Now(),
		ProductionWh: status.lifetimeKWh * wattHoursPerKWh,
		Watt:         status.powerW,
		PanelCount:   status.invertersOnline,
		Inverters:    inverters,
	}, nil
}

func gateway(ecuID string) domain.SolarGateway {
	return domain.SolarGateway{
		Serial:       ecuID,
		Manufacturer: "APsystems",
		Model:        "ECU",
		InverterMetrics: []domain.InverterMetric{
			domain.MetricPower,
			domain.MetricACVoltage,
			domain.MetricACFrequency,
			domain.MetricTemperature,
		},
	}
}

func (r *ECUReader) fetch(ctx context.Context, path string) (_ []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", path, err)
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get %s: unexpected status %s", path, resp.Status)
	}
	var body bytes.Buffer
	if _, err = body.ReadFrom(io.LimitReader(resp.Body, maxPageBytes)); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return body.Bytes(), nil
}
