package qdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	qdbclient "github.com/questdb/go-questdb-client/v3"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const historyRequestTimeout = 10 * time.Second

// SolarHistoryStore implements domain.SolarHistoryRepository. It uses the HTTP
// API because ILP over TCP neither confirms writes nor reads them back.
//
// <measurement>_power holds the power samples. <measurement>_energy_daily holds
// one row per day, written last, with the number of samples of that day. A day
// is complete when that row exists and all its samples are there.
// <measurement>_backfill_failures logs the failed attempts to copy a day. All
// tables are deduplicated, so storing a day again replaces it.
type SolarHistoryStore struct {
	address      string
	user         string
	password     string
	client       *http.Client
	powerTable   string
	energyTable  string
	failureTable string
}

// NewSolarHistoryStore creates the tables if they do not exist. The port in cfg
// is the one of the HTTP API.
func NewSolarHistoryStore(
	ctx context.Context, cfg Config, measurement string,
) (*SolarHistoryStore, error) {
	s := &SolarHistoryStore{
		address:      net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		user:         cfg.User,
		password:     cfg.Password,
		client:       &http.Client{Timeout: historyRequestTimeout},
		powerTable:   measurement + "_power",
		energyTable:  measurement + "_energy_daily",
		failureTable: measurement + "_backfill_failures",
	}
	for table, columns := range map[string]string{
		s.powerTable:   "ProductionWatt DOUBLE",
		s.energyTable:  "ProductionWattHours DOUBLE, SampleCount LONG",
		s.failureTable: "Day TIMESTAMP, Reason VARCHAR",
	} {
		_, err := s.query(ctx, fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS "%s" (timestamp TIMESTAMP, EnvoySerialNumber SYMBOL, %s)
			TIMESTAMP(timestamp) PARTITION BY MONTH WAL DEDUP UPSERT KEYS(timestamp, EnvoySerialNumber)`,
			table, columns,
		))
		if err != nil {
			return nil, fmt.Errorf("create %s: %w", table, err)
		}
	}
	return s, nil
}

// ReadSolarArchive implements domain.SolarHistoryRepository.
func (s *SolarHistoryStore) ReadSolarArchive(
	ctx context.Context, gatewaySerial string, loc *time.Location,
) (domain.SolarArchive, error) {
	production, err := s.completeDays(ctx, gatewaySerial, loc)
	if err != nil {
		return domain.SolarArchive{}, err
	}
	failures, err := s.failures(ctx, gatewaySerial, loc)
	if err != nil {
		return domain.SolarArchive{}, err
	}
	return domain.SolarArchive{ProductionWh: production, Failures: failures}, nil
}

func (s *SolarHistoryStore) completeDays(
	ctx context.Context, gatewaySerial string, loc *time.Location,
) (map[domain.Date]float64, error) {
	samples, err := s.sampleCounts(ctx, gatewaySerial, loc)
	if err != nil {
		return nil, err
	}
	rows, err := s.query(ctx, fmt.Sprintf(
		`SELECT timestamp, coalesce(ProductionWattHours, 0.0), SampleCount FROM "%s" WHERE EnvoySerialNumber = %s`,
		s.energyTable, quote(gatewaySerial),
	))
	if err != nil {
		return nil, err
	}
	complete := make(map[domain.Date]float64, len(rows))
	for _, row := range rows {
		var start time.Time
		var productionWh float64
		var count int64
		if err = scan(row, &start, &productionWh, &count); err != nil {
			return nil, err
		}
		if date := domain.DateOf(start.In(loc)); samples[date] >= count {
			complete[date] = productionWh
		}
	}
	return complete, nil
}

func (s *SolarHistoryStore) sampleCounts(
	ctx context.Context, gatewaySerial string, loc *time.Location,
) (map[domain.Date]int64, error) {
	rows, err := s.query(ctx, fmt.Sprintf(
		`SELECT timestamp_floor('d', to_timezone(timestamp, %s)) day, count() FROM "%s"
		WHERE EnvoySerialNumber = %s`,
		quote(loc.String()), s.powerTable, quote(gatewaySerial),
	))
	if err != nil {
		return nil, err
	}
	samples := make(map[domain.Date]int64, len(rows))
	for _, row := range rows {
		var day time.Time
		var count int64
		if err = scan(row, &day, &count); err != nil {
			return nil, err
		}
		samples[domain.DateOf(day)] = count
	}
	return samples, nil
}

func (s *SolarHistoryStore) failures(
	ctx context.Context, gatewaySerial string, loc *time.Location,
) (map[domain.Date]domain.SolarCopyFailures, error) {
	rows, err := s.query(ctx, fmt.Sprintf(
		`SELECT Day, count() failures, max(timestamp) last FROM "%s" WHERE EnvoySerialNumber = %s`,
		s.failureTable, quote(gatewaySerial),
	))
	if err != nil {
		return nil, err
	}
	failures := make(map[domain.Date]domain.SolarCopyFailures, len(rows))
	for _, row := range rows {
		var start, last time.Time
		var count int
		if err = scan(row, &start, &count, &last); err != nil {
			return nil, err
		}
		failures[domain.DateOf(start.In(loc))] = domain.SolarCopyFailures{
			Count: count, Last: domain.DateOf(last.In(loc)),
		}
	}
	return failures, nil
}

// RecordSolarCopyFailure implements domain.SolarHistoryRepository.
func (s *SolarHistoryStore) RecordSolarCopyFailure(ctx context.Context, failure domain.SolarCopyFailure) error {
	return s.write(ctx, func(sender qdbclient.LineSender) error {
		return sender.Table(s.failureTable).
			Symbol("EnvoySerialNumber", failure.GatewaySerial).
			TimestampColumn("Day", failure.DayStart).
			StringColumn("Reason", failure.Reason).
			At(ctx, failure.Time)
	})
}

// StoreSolarDay implements domain.SolarHistoryRepository.
func (s *SolarHistoryStore) StoreSolarDay(ctx context.Context, day domain.SolarDay) error {
	if err := s.storeSamples(ctx, day); err != nil {
		return err
	}
	return s.write(ctx, func(sender qdbclient.LineSender) error {
		row := sender.Table(s.energyTable).
			Symbol("EnvoySerialNumber", day.GatewaySerial).
			Int64Column("SampleCount", int64(len(day.Samples)))
		// Without any data the production is unknown, not zero.
		if len(day.Samples) > 0 || day.ProductionWh > 0 {
			row = row.Float64Column("ProductionWattHours", day.ProductionWh)
		}
		return row.At(ctx, day.Start)
	})
}

func (s *SolarHistoryStore) storeSamples(ctx context.Context, day domain.SolarDay) error {
	if len(day.Samples) == 0 {
		return nil
	}
	err := s.write(ctx, func(sender qdbclient.LineSender) error {
		for _, sample := range day.Samples {
			rowErr := sender.Table(s.powerTable).
				Symbol("EnvoySerialNumber", day.GatewaySerial).
				Float64Column("ProductionWatt", sample.Watt).
				At(ctx, sample.Time)
			if rowErr != nil {
				return rowErr
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	if _, err = s.query(ctx, fmt.Sprintf("SELECT wait_wal_table(%s)", quote(s.powerTable))); err != nil {
		return err
	}
	rows, err := s.query(ctx, fmt.Sprintf(
		`SELECT count() FROM "%s" WHERE EnvoySerialNumber = %s AND timestamp >= %d AND timestamp < %d`,
		s.powerTable, quote(day.GatewaySerial),
		day.Start.UnixMicro(), day.Date.AddDays(1).Start(day.Start.Location()).UnixMicro(),
	))
	if err != nil {
		return err
	}
	var stored int
	if len(rows) != 1 {
		return errors.New("questdb: count returned no row")
	}
	if err = scan(rows[0], &stored); err != nil {
		return err
	}
	if stored < len(day.Samples) {
		return fmt.Errorf("questdb: stored %d of %d samples", stored, len(day.Samples))
	}
	return nil
}

func (s *SolarHistoryStore) write(ctx context.Context, build func(sender qdbclient.LineSender) error) error {
	sender, err := qdbclient.NewLineSender(
		ctx, qdbclient.WithHttp(), qdbclient.WithAddress(s.address),
		qdbclient.WithBasicAuth(s.user, s.password), qdbclient.WithAutoFlushDisabled(),
	)
	if err != nil {
		return fmt.Errorf("questdb: create sender: %w", err)
	}
	if err = build(sender); err == nil {
		err = sender.Flush(ctx)
	}
	return errors.Join(err, sender.Close(ctx))
}

func (s *SolarHistoryStore) query(ctx context.Context, sql string) ([][]json.RawMessage, error) {
	address := url.URL{
		Scheme: "http", Host: s.address, Path: "/exec", RawQuery: url.Values{"query": {sql}}.Encode(),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("questdb: build request: %w", err)
	}
	req.SetBasicAuth(s.user, s.password)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("questdb: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	var result struct {
		Dataset [][]json.RawMessage `json:"dataset"`
		Error   string              `json:"error"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("questdb: status %s: %w", resp.Status, err)
	}
	if resp.StatusCode != http.StatusOK || result.Error != "" {
		return nil, fmt.Errorf("questdb: status %s: %s", resp.Status, result.Error)
	}
	return result.Dataset, nil
}

func scan(row []json.RawMessage, targets ...any) error {
	if len(row) != len(targets) {
		return fmt.Errorf("questdb: row has %d columns, want %d", len(row), len(targets))
	}
	for i, target := range targets {
		if err := json.Unmarshal(row[i], target); err != nil {
			return fmt.Errorf("questdb: column %d: %w", i, err)
		}
	}
	return nil
}

func quote(literal string) string {
	return "'" + strings.ReplaceAll(literal, "'", "''") + "'"
}
