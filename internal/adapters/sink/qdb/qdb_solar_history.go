package qdb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	qdbclient "github.com/questdb/go-questdb-client/v3"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

// SolarHistoryStore implements domain.SolarHistoryRepository over the HTTP API,
// because ILP over TCP neither confirms writes nor reads them back.
//
// <measurement>_power holds the power samples. <measurement>_energy_daily holds
// one row per day, written last, with the number of samples of that day. A day
// is complete when that row exists and all its samples are there.
// <measurement>_backfill_failures logs the failed attempts to copy a day. The
// tables are deduplicated on timestamp and gateway, so storing a day again
// overwrites its rows. Samples that the gateway no longer returns stay.
//
// The store is for one goroutine.
type SolarHistoryStore struct {
	*sqlAPI

	powerTable   string
	energyTable  string
	failureTable string

	sender qdbclient.LineSender
}

func NewSolarHistoryStore(cfg Config, measurement string, logger *slog.Logger) *SolarHistoryStore {
	return &SolarHistoryStore{
		sqlAPI:       newSQLAPI(cfg, logger),
		powerTable:   measurement + "_power",
		energyTable:  measurement + "_energy_daily",
		failureTable: measurement + "_backfill_failures",
	}
}

// PrepareSolarArchive implements domain.SolarHistoryRepository.
func (s *SolarHistoryStore) PrepareSolarArchive(ctx context.Context) error {
	tables := []struct{ name, columns string }{
		{s.powerTable, "ProductionWatt DOUBLE"},
		{s.energyTable, "ProductionWattHours DOUBLE, SampleCount LONG"},
		{s.failureTable, "Day TIMESTAMP, Reason VARCHAR"},
	}
	for _, table := range tables {
		_, err := s.query(ctx, fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS "%s" (timestamp TIMESTAMP, EnvoySerialNumber SYMBOL, %s)
			TIMESTAMP(timestamp) PARTITION BY MONTH WAL DEDUP UPSERT KEYS(timestamp, EnvoySerialNumber)`,
			table.name, table.columns,
		))
		if err != nil {
			return fmt.Errorf("create %s: %w", table.name, err)
		}
	}
	return nil
}

// ReadSolarArchive implements domain.SolarHistoryRepository.
func (s *SolarHistoryStore) ReadSolarArchive(
	ctx context.Context, gatewaySerial string, loc *time.Location,
) (domain.SolarArchive, error) {
	// QuestDB groups the samples by day and knows time zones by IANA name only.
	if loc.String() == time.Local.String() {
		return domain.SolarArchive{}, errors.New("questdb: the time zone of the gateway has no name")
	}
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
func (s *SolarHistoryStore) RecordSolarCopyFailure(
	ctx context.Context, gatewaySerial string, loc *time.Location, failure domain.SolarCopyFailure,
) error {
	return s.write(ctx, func(sender qdbclient.LineSender) error {
		return sender.Table(s.failureTable).
			Symbol("EnvoySerialNumber", gatewaySerial).
			TimestampColumn("Day", failure.Date.Start(loc)).
			StringColumn("Reason", failure.Reason).
			At(ctx, failure.Time)
	})
}

// StoreSolarDay implements domain.SolarHistoryRepository.
func (s *SolarHistoryStore) StoreSolarDay(
	ctx context.Context, gatewaySerial string, loc *time.Location, day domain.SolarDay,
) error {
	if err := s.storeSamples(ctx, gatewaySerial, loc, day); err != nil {
		return err
	}
	return s.write(ctx, func(sender qdbclient.LineSender) error {
		row := sender.Table(s.energyTable).
			Symbol("EnvoySerialNumber", gatewaySerial).
			Int64Column("SampleCount", int64(len(day.Samples)))
		// Without any data the production is unknown, not zero.
		if len(day.Samples) > 0 || day.ProductionWh > 0 {
			row = row.Float64Column("ProductionWattHours", day.ProductionWh)
		}
		return row.At(ctx, day.Date.Start(loc))
	})
}

func (s *SolarHistoryStore) storeSamples(
	ctx context.Context, gatewaySerial string, loc *time.Location, day domain.SolarDay,
) error {
	if len(day.Samples) == 0 {
		return nil
	}
	err := s.write(ctx, func(sender qdbclient.LineSender) error {
		for _, sample := range day.Samples {
			rowErr := sender.Table(s.powerTable).
				Symbol("EnvoySerialNumber", gatewaySerial).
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

	stored, err := s.storedSamples(ctx, gatewaySerial, day.Date.Start(loc), day.Date.AddDays(1).Start(loc))
	if err != nil {
		return err
	}
	if stored < len(day.Samples) {
		return fmt.Errorf("questdb: stored %d of %d samples", stored, len(day.Samples))
	}
	return nil
}

// storedSamples counts what QuestDB has applied of the write-ahead log.
func (s *SolarHistoryStore) storedSamples(
	ctx context.Context, gatewaySerial string, from, until time.Time,
) (int, error) {
	if _, err := s.query(ctx, fmt.Sprintf("SELECT wait_wal_table(%s)", quote(s.powerTable))); err != nil {
		return 0, err
	}
	rows, err := s.query(ctx, fmt.Sprintf(
		`SELECT count() FROM "%s" WHERE EnvoySerialNumber = %s AND timestamp >= %d AND timestamp < %d`,
		s.powerTable, quote(gatewaySerial), from.UnixMicro(), until.UnixMicro(),
	))
	if err != nil {
		return 0, err
	}
	if len(rows) != 1 {
		return 0, errors.New("questdb: count returned no row")
	}
	var stored int
	return stored, scan(rows[0], &stored)
}

// write sends the rows of build in one request. It gives up the sender after a
// failure, since the sender can still hold rows of the failed write.
func (s *SolarHistoryStore) write(ctx context.Context, build func(sender qdbclient.LineSender) error) error {
	if s.sender == nil {
		sender, err := qdbclient.NewLineSender(
			ctx, qdbclient.WithHttp(), qdbclient.WithAddress(s.address),
			qdbclient.WithBasicAuth(s.user, s.password), qdbclient.WithAutoFlushDisabled(),
		)
		if err != nil {
			return fmt.Errorf("questdb: create sender: %w", err)
		}
		s.sender = sender
	}
	err := build(s.sender)
	if err == nil {
		err = s.sender.Flush(ctx)
	}
	if err != nil {
		s.closeSender(ctx)
	}
	return err
}

func (s *SolarHistoryStore) closeSender(ctx context.Context) {
	if s.sender == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dbCloseTimeout)
	defer cancel()
	if err := s.sender.Close(closeCtx); err != nil {
		s.logger.WarnContext(ctx, "questdb: closing history sender", slog.Any("error", err))
	}
	s.sender = nil
}

// Close releases the connection to QuestDB. The store can be used again.
func (s *SolarHistoryStore) Close() error {
	s.closeSender(context.Background())
	return nil
}
