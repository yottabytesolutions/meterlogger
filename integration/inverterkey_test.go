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

const (
	clearLedger = "DELETE FROM meterlogger_schema_migrations WHERE component = '%s'"
	// forgetKey makes the next migration put the key on the tables again, as
	// after a run that failed before it recorded the version.
	forgetKey = clearLedger + " AND version = 3"
)

// testInverterKey upgrades a version 1 table with duplicate rows and checks
// that a report that is stored again replaces the first one. It then repeats
// the key migration on the upgraded tables, which must leave the rows alone.
func testInverterKey(
	t *testing.T,
	legacy legacyTable,
	newStore func(ctx context.Context) (domain.SolarRepository, error),
) {
	t.Helper()
	ctx := t.Context()
	db := openRaw(t, legacy.driver, legacy.dsn)
	exec := func(statement string) {
		t.Helper()
		if statement == "" {
			return
		}
		if _, execErr := db.ExecContext(ctx, statement); execErr != nil {
			t.Fatalf("%s: %v", statement, execErr)
		}
	}

	if _, err := newStore(ctx); err != nil {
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
	verifyInverterRows(t, db, legacy.final)

	exec(fmt.Sprintf(forgetKey, legacy.component))
	if _, err = newStore(ctx); err != nil {
		t.Fatalf("repeat the key migration: %v", err)
	}
	verifyInverterRows(t, db, legacy.final)
}

// verifyInverterRows expects two old reports of 5 W and two new ones that were
// replaced by 200 W.
func verifyInverterRows(t *testing.T, db *sql.DB, final string) {
	t.Helper()
	var rows, watts int
	query := "SELECT COUNT(*), SUM(watts) FROM upgraded_inverters" + final
	if err := db.QueryRowContext(t.Context(), query).Scan(&rows, &watts); err != nil {
		t.Fatal(err)
	}
	if rows != 4 || watts != 410 {
		t.Errorf("got %d rows with %d W, want 4 rows with 410 W", rows, watts)
	}
}

// sqlStore builds the solar store of a sink that is based on sqlsink.
func sqlStore(db *sqlsink.DB) func(ctx context.Context) (domain.SolarRepository, error) {
	return func(ctx context.Context) (domain.SolarRepository, error) {
		return sqlsink.NewSolarStore(ctx, db, "upgraded", testLogger())
	}
}

func postgresDSN(p dbParams) string {
	dsn := url.URL{
		Scheme: "postgres", User: url.UserPassword(p.User, p.Password),
		Host: net.JoinHostPort(p.Host, strconv.Itoa(p.Port)), Path: "/" + p.Database,
	}
	return dsn.String()
}

func mysqlDSN(p dbParams) string {
	return p.User + ":" + p.Password + "@tcp(" + net.JoinHostPort(p.Host, strconv.Itoa(p.Port)) + ")/" + p.Database
}

func clickHouseDSN(p dbParams) string {
	dsn := url.URL{
		Scheme: "clickhouse", User: url.UserPassword(p.User, p.Password),
		Host: net.JoinHostPort(p.Host, strconv.Itoa(p.Port)), Path: "/" + p.Database,
	}
	return dsn.String()
}

func TestPostgresInverterKey(t *testing.T) {
	p := paramsFromEnv(t, "POSTGRES", 5432, "meter", "meterpass")
	db, err := postgres.New(t.Context(), postgresConfig(p), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	testInverterKey(t, legacyTable{
		driver: "pgx", dsn: postgresDSN(p), component: "postgres_solar_upgraded",
		timestamp: "TIMESTAMPTZ NOT NULL", text: "TEXT",
	}, sqlStore(db))
}

func TestTimescaleDBInverterKey(t *testing.T) {
	p := paramsFromEnv(t, "TIMESCALEDB", 5432, "meter", "meterpass")
	db, err := timescaledb.New(t.Context(), timescaledbConfig(p), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	testInverterKey(t, legacyTable{
		driver: "pgx", dsn: postgresDSN(p), component: "timescaledb_solar_upgraded",
		timestamp: "TIMESTAMPTZ NOT NULL", text: "TEXT",
		prepare: "SELECT create_hypertable('upgraded_inverters', 'ts')",
	}, sqlStore(db))
}

func TestMySQLInverterKey(t *testing.T) {
	p := paramsFromEnv(t, "MYSQL", 3306, "meter", "meterpass")
	db, err := mysql.New(t.Context(), mysqlConfig(p), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	testInverterKey(t, legacyTable{
		driver:    "mysql",
		dsn:       mysqlDSN(p),
		component: "mysql_solar_upgraded",
		timestamp: "DATETIME(6) NOT NULL", text: "VARCHAR(255)",
	}, sqlStore(db))
}

func TestClickHouseInverterKey(t *testing.T) {
	p := paramsFromEnv(t, "CLICKHOUSE", 9000, "default", "")
	db, err := clickhouse.New(t.Context(), clickHouseConfig(p), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, db)
	testInverterKey(t, legacyTable{
		driver:    "clickhouse",
		dsn:       clickHouseDSN(p),
		component: "clickhouse_solar_upgraded",
		timestamp: "DateTime64(9, 'UTC')", text: "String",
		engine: "ENGINE = MergeTree ORDER BY (ts, inverter_serial)", final: " FINAL",
	}, func(ctx context.Context) (domain.SolarRepository, error) {
		return clickhouse.NewSolarStore(ctx, db, "upgraded", testLogger())
	})
}
