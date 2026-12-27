//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/postgres"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/sqlsink"
)

func TestPostgresSink(t *testing.T) {
	p := paramsFromEnv(t, "POSTGRES", 5432, "meter", "meterpass")
	open := func(ctx context.Context) (*sqlsink.DB, error) {
		return postgres.New(ctx, postgresConfig(p), testLogger())
	}
	testSQLSink(t, open, openRaw(t, "pgx", postgresDSN(p)))
}

func postgresConfig(p dbParams) postgres.Config {
	return postgres.Config{
		Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Database: p.Database, SSLMode: sslDisabled,
	}
}
