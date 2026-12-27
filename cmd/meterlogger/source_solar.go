package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/clickhouse"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/mqtt"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/multisink"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/qdb"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/sqlsink"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/source/apsystems"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/source/enphase"
	"github.com/yottabytesolutions/meterlogger/internal/config"
	"github.com/yottabytesolutions/meterlogger/internal/domain"
	"github.com/yottabytesolutions/meterlogger/internal/healthserver"
	"github.com/yottabytesolutions/meterlogger/internal/metrics"
	"github.com/yottabytesolutions/meterlogger/internal/service"
)

func buildSolarSinks(
	ctx context.Context, l *slog.Logger,
	healthSrv *healthserver.Server,
	dbs dbConnections,
) []domain.SolarRepository {
	source := cfg.SolarSource()
	return buildSourceSinks(ctx, l, healthSrv, dbs, source.Measurement,
		func(c *qdb.DBClient, m string, l *slog.Logger) domain.SolarRepository {
			return qdb.NewQuestDBSolarWriter(ctx, c, m, l)
		},
		func(c *mqtt.Client, m string, l *slog.Logger) domain.SolarRepository {
			return mqtt.NewSolarWriter(c, m, source.ScrapeInterval, l)
		},
		func(ctx context.Context, db *sqlsink.DB, m string, l *slog.Logger) (domain.SolarRepository, error) {
			return sqlsink.NewSolarStore(ctx, db, m, l)
		},
		func(ctx context.Context, db *clickhouse.DB, m string, l *slog.Logger) (domain.SolarRepository, error) {
			return clickhouse.NewSolarStore(ctx, db, m, l)
		},
	)
}

// newSolarReader builds the reader for the named solar gateway. Shared by
// runSolarMeter and the solar probe so both exercise the same wiring.
//
//nolint:ireturn // factory selects between reader implementations behind the domain port
func newSolarReader(gateway string, l *slog.Logger) (domain.SolarReader, error) {
	switch gateway {
	case config.SolarEnphase:
		return enphase.NewEnvoyReader(enphase.Config{
			EnvoyURL: cfg.Enphase.EnvoyURL,
			User:     cfg.Enphase.User,
			Password: cfg.Enphase.Password,
			Serial:   cfg.Enphase.Serial,
		}, l), nil
	case config.SolarAPsystems:
		return apsystems.NewECUReader(cfg.APsystems.ECUURL), nil
	}
	return nil, fmt.Errorf("no reader for solar gateway %q", gateway)
}

func newSolarHistoryStore(ctx context.Context, l *slog.Logger, measurement string) *qdb.SolarHistoryStore {
	store, err := qdb.NewSolarHistoryStore(ctx, qdb.Config{
		Host:     cfg.QuestDB.Host,
		HTTPPort: cfg.QuestDB.HTTPPort,
		User:     cfg.QuestDB.User,
		Password: cfg.QuestDB.Password,
	}, measurement)
	if err != nil {
		l.ErrorContext(ctx, "questdb history store init failed", slog.Any("error", err))
		osExit(1)
	}
	return store
}

func runSolarMeter(
	ctx context.Context, l *slog.Logger,
	healthSrv *healthserver.Server,
	appMetrics *metrics.Metrics,
	dbs dbConnections,
) {
	sinks := buildSolarSinks(ctx, l, healthSrv, dbs)
	if len(sinks) == 0 {
		l.WarnContext(ctx, "solar source enabled but no sinks available; skipping")
		return
	}
	repo := multisink.NewSolarRepository(sinks, l)
	defer func() {
		if err := repo.Close(); err != nil {
			l.ErrorContext(ctx, "solar repo close error", slog.Any("error", err))
		}
	}()

	source := cfg.SolarSource()
	reader, err := newSolarReader(source.Name, l)
	if err != nil {
		l.ErrorContext(ctx, "failed to create solar reader", slog.Any("error", err))
		os.Exit(1)
	}

	var backfill sync.WaitGroup
	defer backfill.Wait()
	if history, ok := reader.(domain.SolarHistoryReader); ok && source.Backfill {
		store := newSolarHistoryStore(ctx, l, source.Measurement)
		backfill.Go(func() {
			startService(ctx, l, "Solar Backfill", service.NewSolarBackfillService(history, store, l))
		})
	}

	startService(
		ctx, l, "Solar Meter", service.NewSolarLoggingService(
			reader,
			repo,
			source.ScrapeInterval,
			cfg.FlushInterval,
			l,
		).WithMetrics(appMetrics),
	)
}
