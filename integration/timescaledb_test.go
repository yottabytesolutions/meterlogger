//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/sqlsink"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/timescaledb"
)

func TestTimescaleDBSink(t *testing.T) {
	p := paramsFromEnv(t, "TIMESCALEDB", 5432, "meter", "meterpass")
	open := func(ctx context.Context) (*sqlsink.DB, error) {
		return timescaledb.New(ctx, timescaledbConfig(p), testLogger())
	}
	testSQLSink(t, open, openRaw(t, "pgx", postgresDSN(p)))
}

func timescaledbConfig(p dbParams) timescaledb.Config {
	return timescaledb.Config{
		Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Database: p.Database, SSLMode: sslDisabled,
	}
}
