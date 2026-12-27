//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/mysql"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/sqlsink"
)

func TestMySQLSink(t *testing.T) {
	p := paramsFromEnv(t, "MYSQL", 3306, "meter", "meterpass")
	open := func(ctx context.Context) (*sqlsink.DB, error) {
		return mysql.New(ctx, mysqlConfig(p), testLogger())
	}
	testSQLSink(t, open, openRaw(t, "mysql", mysqlDSN(p)))
}

func mysqlConfig(p dbParams) mysql.Config {
	return mysql.Config{
		Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Database: p.Database,
	}
}
