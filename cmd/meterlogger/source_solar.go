package main

import (
	"context"
	"fmt"
	"log/slog"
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
			return qdb.NewQuestDBSolarWriter(c, m, l)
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

// solarReaders holds the ports of one gateway. history is nil for a gateway
// that remembers nothing.
type solarReaders struct {
	live    domain.SolarReader
	history domain.SolarHistoryReader
}

// newSolarReaders builds the readers for the named solar gateway. Shared by
// runSolarMeter and the solar probe so both exercise the same wiring.
func newSolarReaders(ctx context.Context, gateway string, l *slog.Logger) (solarReaders, error) {
	switch gateway {
	case config.SolarEnphase:
		reader, err := newEnphaseReader(ctx, l)
		if err != nil {
			return solarReaders{}, err
		}
		return solarReaders{live: reader}, nil
	case config.SolarAPsystems:
		ecu := apsystems.NewECUReader(cfg.APsystems.ECUURL, l)
		return solarReaders{live: ecu, history: ecu}, nil
	}
	return solarReaders{}, fmt.Errorf("no reader for solar gateway %q", gateway)
}

// newEnphaseReader opens the token file, so an unusable Enphase.TokenFile
// stops the start instead of the first login.
func newEnphaseReader(ctx context.Context, l *slog.Logger) (*enphase.EnvoyReader, error) {
	gateway := enphase.Config{EnvoyURL: cfg.Enphase.EnvoyURL, Serial: cfg.Enphase.Serial}
	if cfg.Enphase.Token != "" {
		token, err := enphase.NewConfiguredToken(ctx, cfg.Enphase.Token, l)
		if err != nil {
			return nil, err
		}
		return enphase.NewEnvoyReader(gateway, token, l), nil
	}
	tokens, err := enphase.OpenLoginTokens(ctx, enphase.LoginConfig{
		User:      cfg.Enphase.User,
		Password:  cfg.Enphase.Password,
		Serial:    cfg.Enphase.Serial,
		TokenFile: cfg.Enphase.TokenFile,
	}, l)
	if err != nil {
		return nil, err
	}
	return enphase.NewEnvoyReader(gateway, tokens, l), nil
}

// runSolarBackfill returns when the context is cancelled. QuestDB is first
// contacted by a backfill run, so an outage delays the backfill and nothing else.
func runSolarBackfill(ctx context.Context, l *slog.Logger, history domain.SolarHistoryReader, measurement string) {
	store := qdb.NewSolarHistoryStore(questDBConfig(), measurement, l)
	defer func() {
		if err := store.Close(); err != nil {
			l.ErrorContext(ctx, "solar history store close error", slog.Any("error", err))
		}
	}()
	startService(ctx, l, "Solar Backfill", service.NewSolarBackfillService(history, store, l))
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
	readers, err := newSolarReaders(ctx, source.Name, l)
	if err == nil && source.Backfill && readers.history == nil {
		err = fmt.Errorf("solar gateway %s has no history to backfill", source.Name)
	}
	if err != nil {
		l.ErrorContext(ctx, "failed to create solar reader", slog.Any("error", err))
		osExit(1)
		return
	}

	var backfill sync.WaitGroup
	defer backfill.Wait()
	if source.Backfill {
		backfill.Go(func() { runSolarBackfill(ctx, l, readers.history, source.Measurement) })
	}

	solar := service.NewSolarLoggingService(
		readers.live, repo, source.ScrapeInterval, cfg.FlushInterval, l,
	).WithMetrics(appMetrics)
	if healthSrv != nil {
		healthSrv.Register(solar.Availability())
	}
	startService(ctx, l, "Solar Meter", solar)
}
