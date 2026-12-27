// Package apsystems implements the APsystems ECU solar reader. It scrapes the
// local web interface of Linux-based ECUs (verified on an ECU-3 with software
// V4.1), which has no API for current readings and no authentication.
package apsystems

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const (
	homePath     = "/index.php/home"
	realtimePath = "/index.php/realtimedata"

	requestTimeout  = 10 * time.Second
	maxPageBytes    = 1 << 20
	wattHoursPerKWh = 1000
)

// ECUReader implements domain.SolarReader and domain.SolarHistoryReader for an
// APsystems ECU. The ECU gets one request at a time.
type ECUReader struct {
	baseURL      string
	client       *http.Client
	logger       *slog.Logger
	historyPause time.Duration
	inUse        sync.Mutex
}

func NewECUReader(baseURL string, logger *slog.Logger) *ECUReader {
	return &ECUReader{
		baseURL:      strings.TrimRight(baseURL, "/"),
		client:       &http.Client{Timeout: requestTimeout},
		logger:       logger,
		historyPause: historyPause,
	}
}

// ReadSolarData reads the system totals and the inverter table. The table is
// empty after dark, which yields a snapshot without inverters.
func (r *ECUReader) ReadSolarData(ctx context.Context) (domain.SolarData, error) {
	homePage, err := r.get(ctx, homePath)
	if err != nil {
		return domain.SolarData{}, err
	}
	status, err := parseHome(homePage)
	if err != nil {
		return domain.SolarData{}, fmt.Errorf("parse %s: %w", homePath, err)
	}

	realtimePage, err := r.get(ctx, realtimePath)
	if err != nil {
		return domain.SolarData{}, err
	}
	inverters, err := parseRealtime(realtimePage, status.location)
	if err != nil {
		return domain.SolarData{}, fmt.Errorf("parse %s: %w", realtimePath, err)
	}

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

func (r *ECUReader) get(ctx context.Context, path string) ([]byte, error) {
	return r.fetch(ctx, http.MethodGet, path, http.NoBody)
}

func (r *ECUReader) fetch(ctx context.Context, method, path string, form io.Reader) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, r.baseURL+path, form)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	r.inUse.Lock()
	defer r.inUse.Unlock()
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", domain.ErrDeviceUnavailable, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			r.logger.WarnContext(ctx, "failed to close ECU response", slog.Any("error", closeErr))
		}
	}()

	if resp.StatusCode >= http.StatusInternalServerError {
		return nil, fmt.Errorf("%w: %s %s: status %s", domain.ErrDeviceUnavailable, method, path, resp.Status)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s %s: unexpected status %s", method, path, resp.Status)
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read %s: %w", domain.ErrDeviceUnavailable, path, err)
	}
	if len(page) > maxPageBytes {
		return nil, fmt.Errorf("%s %s: answer exceeds %d bytes", method, path, maxPageBytes)
	}
	return page, nil
}
