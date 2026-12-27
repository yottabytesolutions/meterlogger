package clickhouse_test

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/clickhouse"
)

func testPingDB(t *testing.T) (*clickhouse.DB, sqlmock.Sqlmock) {
	t.Helper()
	rawDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	t.Cleanup(func() { _ = rawDB.Close() })
	return clickhouse.NewDBFromSQL(rawDB, testLogger()), mock
}

func TestDB_Name(t *testing.T) {
	db, _ := testDB(t)
	if name := db.Name(); name != "clickhouse" {
		t.Errorf("Name() = %q, want clickhouse", name)
	}
}

func TestDB_Close(t *testing.T) {
	db, mock := testDB(t)
	mock.ExpectClose()
	if err := db.Close(); err != nil {
		t.Errorf("Close() error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestDB_Check_Success(t *testing.T) {
	db, mock := testPingDB(t)
	mock.ExpectPing()
	if err := db.Check(context.Background()); err != nil {
		t.Errorf("Check() error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestDB_Check_Error(t *testing.T) {
	db, mock := testPingDB(t)
	mock.ExpectPing().WillReturnError(errors.New("ping failed"))
	if err := db.Check(context.Background()); err == nil {
		t.Error("Check() expected error, got nil")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// ClickHouse migrator uses SELECT COALESCE and CREATE TABLE IF NOT EXISTS (ClickHouse DDL).
func expectCHMigrationFull(mock sqlmock.Sqlmock, component string, createCount int) {
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS meterlogger_schema_migrations").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT COALESCE").
		WithArgs(component).
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(0))
	for range createCount {
		mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectExec("INSERT INTO meterlogger_schema_migrations").
		WillReturnResult(sqlmock.NewResult(1, 1))
}

const (
	colSerialNo = "serial_no"
	colNodeID   = "node_id"
)

func expectAddKey(mock sqlmock.Sqlmock, devices ...[2]string) {
	for _, table := range devices {
		name, device := table[0], table[1]
		keyed := name + "_keyed"
		for _, statement := range []string{
			"DROP TABLE IF EXISTS " + keyed,
			"CREATE TABLE " + keyed + " AS " + name + ` ENGINE = ReplacingMergeTree ORDER BY \(ts, ` + device + `\)`,
			"INSERT INTO " + keyed + ` SELECT \* FROM ` + name + `\s+ORDER BY ts, ` + device +
				`, toUInt64\(splitByChar\('_', _part\)\[2\]\), _part_offset\s+` +
				"SETTINGS max_threads = 1, max_insert_threads = 1",
			"EXCHANGE TABLES " + keyed + " AND " + name,
			"DROP TABLE " + keyed,
		} {
			mock.ExpectExec(statement).WillReturnResult(sqlmock.NewResult(0, 0))
		}
	}
	mock.ExpectExec("INSERT INTO meterlogger_schema_migrations").
		WillReturnResult(sqlmock.NewResult(1, 1))
}

func TestNewHeatStore_MigrationRuns(t *testing.T) {
	db, mock := testDB(t)
	expectCHMigrationFull(mock, "clickhouse_heat_heat", 1)
	expectAddKey(mock, [2]string{"heat", colSerialNo})
	_, err := clickhouse.NewHeatStore(context.Background(), db, "heat", testLogger())
	if err != nil {
		t.Fatalf("NewHeatStore: %v", err)
	}
	if metErr := mock.ExpectationsWereMet(); metErr != nil {
		t.Error(metErr)
	}
}

func TestNewGridStore_MigrationRuns(t *testing.T) {
	db, mock := testDB(t)
	// Version 1 creates the table, version 2 adds the peak demand columns;
	// each version records in the ledger.
	expectCHMigrationFull(mock, "clickhouse_grid_grid", 1)
	mock.ExpectExec("ALTER TABLE grid").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO meterlogger_schema_migrations").
		WillReturnResult(sqlmock.NewResult(1, 1))
	expectAddKey(mock, [2]string{"grid", colSerialNo})
	_, err := clickhouse.NewGridStore(context.Background(), db, "grid", testLogger())
	if err != nil {
		t.Fatalf("NewGridStore: %v", err)
	}
	if metErr := mock.ExpectationsWereMet(); metErr != nil {
		t.Error(metErr)
	}
}

func TestNewGasStore_MigrationRuns(t *testing.T) {
	db, mock := testDB(t)
	expectCHMigrationFull(mock, "clickhouse_gas_gas", 1)
	expectAddKey(mock, [2]string{"gas", colSerialNo})
	_, err := clickhouse.NewGasStore(context.Background(), db, "gas", testLogger())
	if err != nil {
		t.Fatalf("NewGasStore: %v", err)
	}
	if metErr := mock.ExpectationsWereMet(); metErr != nil {
		t.Error(metErr)
	}
}

func TestNewSolarStore_MigrationRuns(t *testing.T) {
	db, mock := testDB(t)
	// Version 1 creates the solar and inverter tables; version 2 adds the
	// per-panel device_data columns; version 3 adds
	// the keys; each version records in the ledger.
	expectCHMigrationFull(mock, "clickhouse_solar_solar", 2)
	mock.ExpectExec("ALTER TABLE solar_inverters").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO meterlogger_schema_migrations").
		WillReturnResult(sqlmock.NewResult(1, 1))
	expectAddKey(mock, [2]string{"solar", "envoy_serial"}, [2]string{"solar_inverters", "inverter_serial"})
	_, err := clickhouse.NewSolarStore(context.Background(), db, "solar", testLogger())
	if err != nil {
		t.Fatalf("NewSolarStore: %v", err)
	}
	if metErr := mock.ExpectationsWereMet(); metErr != nil {
		t.Error(metErr)
	}
}

func TestNewDucoStore_MigrationRuns(t *testing.T) {
	db, mock := testDB(t)
	expectCHMigrationFull(mock, "clickhouse_duco_duco", 4)
	expectAddKey(mock, [2]string{"duco_box_general", "rf_home_id"}, [2]string{"duco_node", colNodeID},
		[2]string{"duco_box_node", colNodeID}, [2]string{"duco_valve", colNodeID})
	_, err := clickhouse.NewDucoStore(context.Background(), db, "duco", testLogger())
	if err != nil {
		t.Fatalf("NewDucoStore: %v", err)
	}
	if metErr := mock.ExpectationsWereMet(); metErr != nil {
		t.Error(metErr)
	}
}
