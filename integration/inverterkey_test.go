//go:build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/clickhouse"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/mysql"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/postgres"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/sqlsink"
	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/timescaledb"
	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

// legacyTable is the inverter table that schema version 1 created.
type legacyTable struct {
	driver, dsn string
	// component is the key of the schema in the migration ledger.
	component string
	timestamp string
	text      string
	engine    string
	// prepare runs on the empty table.
	prepare string
	// final makes a query return one row per key before parts are merged.
	final string
}

const clearLedger = "DELETE FROM meterlogger_schema_migrations WHERE component = '%s'"

// testInverterKey upgrades a version 1 table with duplicate rows and checks
// that a report that is stored again replaces the first one.
func testInverterKey(
	t *testing.T,
	legacy legacyTable,
	newStore func(ctx context.Context) (domain.SolarRepository, error),
) {
	t.Helper()
	ctx := t.Context()
	db, err := sql.Open(legacy.driver, legacy.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	exec := func(statement string) {
		t.Helper()
		if statement == "" {
			return
		}
		if _, execErr := db.ExecContext(ctx, statement); execErr != nil {
			t.Fatalf("%s: %v", statement, execErr)
		}
	}

	if _, err = newStore(ctx); err != nil {
		t.Fatalf("create the ledger: %v", err)
	}
	exec("DROP TABLE upgraded")
	exec("DROP TABLE upgraded_inverters")
	exec(fmt.Sprintf(clearLedger, legacy.component))
	exec(fmt.Sprintf(`CREATE TABLE upgraded_inverters (ts %[1]s, envoy_serial %[2]s, inverter_serial %[2]s,
		channel_id INT, operating BOOL, communicating BOOL, producing BOOL, phase %[2]s, watts INT, peak_watts INT) %[3]s`,
		legacy.timestamp, legacy.text, legacy.engine))
	exec(legacy.prepare)
	for _, row := range []string{"11:00:00', 'e1', 'inv1", "11:00:00', 'e1', 'inv1", "11:05:00', 'e1', 'inv2"} {
		exec(`INSERT INTO upgraded_inverters
			(ts, envoy_serial, inverter_serial, channel_id, operating, communicating, producing, phase, watts, peak_watts)
			VALUES ('2026-07-01 ` + row + `', 1, true, true, true, 'L1', 5, 10)`)
	}

	store, err := newStore(ctx)
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	data := solarData()
	second := data.Inverters[0]
	second.SerialNumber = "inv2"
	data.Inverters = append(data.Inverters, second)
	for _, watts := range []int{100, 200} {
		data.ReadingTime = data.ReadingTime.Add(time.Second)
		for i := range data.Inverters {
			data.Inverters[i].LastReportedWatts = watts
		}
		if err = store.StoreSolarData(ctx, data); err != nil {
			t.Fatalf("StoreSolarData: %v", err)
		}
		if err = store.Flush(ctx); err != nil {
			t.Fatalf("Flush: %v", err)
		}
	}

	var rows, watts int
	query := "SELECT COUNT(*), SUM(watts) FROM upgraded_inverters" + legacy.final
	if err = db.QueryRowContext(ctx, query).Scan(&rows, &watts); err != nil {
		t.Fatal(err)
	}
	// Two old reports of 5 W and two new ones that were replaced by 200 W.
	if rows != 4 || watts != 410 {
		t.Errorf("got %d rows with %d W, want 4 rows with 410 W", rows, watts)
	}
}

// sqlStore builds the solar store of a sink that is based on sqlsink.
func sqlStore(
	db *sqlsink.DB, newSolarStore sqlStoreCtor[sqlsink.SolarStore],
) func(ctx context.Context) (domain.SolarRepository, error) {
	return func(ctx context.Context) (domain.SolarRepository, error) {
		return newSolarStore(ctx, db, "upgraded", testLogger())
	}
}

func postgresDSN(p dbParams) string {
	dsn := url.URL{
		Scheme: "postgres", User: url.UserPassword(p.User, p.Password),
		Host: net.JoinHostPort(p.Host, strconv.Itoa(p.Port)), Path: "/" + p.Database,
	}
	return dsn.String()
}

func TestPostgresInverterKey(t *testing.T) {
	p := paramsFromEnv(t, "POSTGRES", 5432, "meter", "meterpass")
	db, err := postgres.New(t.Context(), postgres.Config{
		Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Database: p.Database, SSLMode: sslDisabled,
	}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	testInverterKey(t, legacyTable{
		driver: "pgx", dsn: postgresDSN(p), component: "postgres_solar_upgraded",
		timestamp: "TIMESTAMPTZ NOT NULL", text: "TEXT",
	}, sqlStore(db, postgres.NewSolarStore))
}

func TestTimescaleDBInverterKey(t *testing.T) {
	p := paramsFromEnv(t, "TIMESCALEDB", 5432, "meter", "meterpass")
	db, err := timescaledb.New(t.Context(), timescaledb.Config{
		Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Database: p.Database, SSLMode: sslDisabled,
	}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	testInverterKey(t, legacyTable{
		driver: "pgx", dsn: postgresDSN(p), component: "timescaledb_solar_upgraded",
		timestamp: "TIMESTAMPTZ NOT NULL", text: "TEXT",
		prepare: "SELECT create_hypertable('upgraded_inverters', 'ts')",
	}, sqlStore(db, timescaledb.NewSolarStore))
}

func TestMySQLInverterKey(t *testing.T) {
	p := paramsFromEnv(t, "MYSQL", 3306, "meter", "meterpass")
	db, err := mysql.New(t.Context(), mysql.Config{
		Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Database: p.Database,
	}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	testInverterKey(t, legacyTable{
		driver:    "mysql",
		dsn:       fmt.Sprintf("%s:%s@tcp(%s:%d)/%s", p.User, p.Password, p.Host, p.Port, p.Database),
		component: "mysql_solar_upgraded",
		timestamp: "DATETIME(6) NOT NULL", text: "VARCHAR(255)",
	}, sqlStore(db, mysql.NewSolarStore))
}

func TestClickHouseInverterKey(t *testing.T) {
	p := paramsFromEnv(t, "CLICKHOUSE", 9000, "default", "")
	db, err := clickhouse.New(t.Context(), clickhouse.Config{
		Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Database: p.Database,
	}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	testInverterKey(t, legacyTable{
		driver: "clickhouse",
		dsn: fmt.Sprintf("clickhouse://%s@%s/%s", url.UserPassword(p.User, p.Password),
			net.JoinHostPort(p.Host, strconv.Itoa(p.Port)), p.Database),
		component: "clickhouse_solar_upgraded",
		timestamp: "DateTime64(9, 'UTC')", text: "String",
		engine: "ENGINE = MergeTree ORDER BY (ts, inverter_serial)", final: " FINAL",
	}, func(ctx context.Context) (domain.SolarRepository, error) {
		return clickhouse.NewSolarStore(ctx, db, "upgraded", testLogger())
	})
}
