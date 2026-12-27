package sqlsink_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/sqlsink"
)

var errTest = errors.New("test error")

const coalesceQuery = "SELECT COALESCE"

func testLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

// dialectCase holds hardcoded per-dialect expectations. The prefix strings are
// the migration ledger component key prefixes and must never change.
type dialectCase struct {
	prefix       string
	dialect      sqlsink.Dialect
	versionQuery string
	hypertable   bool
	// transactional tells that addKey runs in one transaction.
	transactional bool
	// addKey holds the statements that put the key on table m_inverters, if the
	// dialect supports that.
	addKey []string
}

func postgresAddKey() []string {
	return []string{
		"DELETE FROM m_inverters older USING m_inverters newer",
		`CREATE UNIQUE INDEX ON m_inverters \("ts", "inverter_serial"\)`,
	}
}

func dialectCases() []dialectCase {
	return []dialectCase{
		{
			prefix: "postgres", dialect: sqlsink.PostgresDialect(), versionQuery: coalesceQuery,
			transactional: true, addKey: postgresAddKey(),
		},
		{prefix: "mysql", dialect: sqlsink.MySQLDialect(), versionQuery: coalesceQuery, addKey: []string{
			"DROP TABLE IF EXISTS m_inverters_keyed, m_inverters_unkeyed",
			"CREATE TABLE m_inverters_keyed LIKE m_inverters",
			"ALTER TABLE m_inverters_keyed ADD UNIQUE KEY",
			"REPLACE INTO m_inverters_keyed SELECT \\* FROM m_inverters",
			"RENAME TABLE m_inverters TO m_inverters_unkeyed, m_inverters_keyed TO m_inverters",
			"DROP TABLE m_inverters_unkeyed",
		}},
		{
			prefix: "timescaledb", dialect: sqlsink.TimescaleDBDialect(),
			versionQuery: coalesceQuery, hypertable: true,
			transactional: true, addKey: postgresAddKey(),
		},
		{prefix: "tdengine", dialect: sqlsink.TDEngineDialect(), versionQuery: "SELECT MAX"},
	}
}

func testDB(t *testing.T, d sqlsink.Dialect) (*sqlsink.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	return sqlsink.NewDBFromSQL(d, db, testLogger()), mock
}

func testPingDB(t *testing.T, d sqlsink.Dialect) (*sqlsink.DB, sqlmock.Sqlmock) {
	t.Helper()
	rawDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	t.Cleanup(func() { _ = rawDB.Close() })
	return sqlsink.NewDBFromSQL(d, rawDB, testLogger()), mock
}

// expectMigrationFull expects a full migration run: ledger table create,
// version query for the exact component key, table creates, version record.
// alterCount is the number of ALTER TABLE statements run by later migration
// versions (grid version 2); each extra version records once more.
func expectMigrationFull(mock sqlmock.Sqlmock, dc dialectCase, component string, tableCount, alterCount int) {
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS meterlogger_schema_migrations").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(dc.versionQuery).
		WithArgs(component).
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(0))
	for range tableCount {
		mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
		if dc.hypertable {
			mock.ExpectExec("SELECT create_hypertable").WillReturnResult(sqlmock.NewResult(0, 0))
		}
	}
	mock.ExpectExec("INSERT INTO meterlogger_schema_migrations").
		WillReturnResult(sqlmock.NewResult(1, 1))
	if alterCount == 0 {
		return
	}
	for range alterCount {
		mock.ExpectExec("ALTER TABLE").WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectExec("INSERT INTO meterlogger_schema_migrations").
		WillReturnResult(sqlmock.NewResult(1, 1))
}

func expectAddKey(mock sqlmock.Sqlmock, dc dialectCase) {
	if dc.transactional {
		mock.ExpectBegin()
	}
	for _, statement := range dc.addKey {
		mock.ExpectExec(statement).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	if dc.transactional {
		mock.ExpectCommit()
	}
	mock.ExpectExec("INSERT INTO meterlogger_schema_migrations").
		WillReturnResult(sqlmock.NewResult(1, 1))
}

// expectMigrationAppliedAt expects the ledger to report version as already
// applied, so no DDL runs.
func expectMigrationAppliedAt(mock sqlmock.Sqlmock, dc dialectCase, component string, version int) {
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS meterlogger_schema_migrations").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(dc.versionQuery).
		WithArgs(component).
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(version))
}

func expectMigrationAlreadyApplied(mock sqlmock.Sqlmock, dc dialectCase, component string) {
	expectMigrationAppliedAt(mock, dc, component, 1)
}

// latestGridVersion is the current grid schema version (peak demand columns).
const latestGridVersion = 2

// latestSolarVersion is the current solar schema version (inverter key).
const latestSolarVersion = 3

func TestDB_Name(t *testing.T) {
	for _, dc := range dialectCases() {
		t.Run(dc.prefix, func(t *testing.T) {
			db, _ := testDB(t, dc.dialect)
			if name := db.Name(); name != dc.prefix {
				t.Errorf("Name() = %q, want %q", name, dc.prefix)
			}
		})
	}
}

func TestDB_Close(t *testing.T) {
	db, mock := testDB(t, sqlsink.PostgresDialect())
	mock.ExpectClose()
	if err := db.Close(); err != nil {
		t.Errorf("Close() error: %v", err)
	}
	if metErr := mock.ExpectationsWereMet(); metErr != nil {
		t.Error(metErr)
	}
}

func TestDB_Check(t *testing.T) {
	db, mock := testPingDB(t, sqlsink.PostgresDialect())
	mock.ExpectPing()
	if err := db.Check(context.Background()); err != nil {
		t.Errorf("Check() error: %v", err)
	}
	mock.ExpectPing().WillReturnError(errTest)
	if err := db.Check(context.Background()); err == nil {
		t.Error("Check() expected error, got nil")
	}
	if metErr := mock.ExpectationsWereMet(); metErr != nil {
		t.Error(metErr)
	}
}

// TestMigrationComponentKeys locks down the migration ledger component keys.
// Existing deployments track applied migrations under these exact strings.
func TestMigrationComponentKeys(t *testing.T) {
	type storeCase struct {
		kind       string
		tableCount int
		alterCount int
		keyed      bool
		construct  func(ctx context.Context, db *sqlsink.DB) error
	}
	stores := []storeCase{
		{kind: "heat", tableCount: 1, construct: func(ctx context.Context, db *sqlsink.DB) error {
			_, err := sqlsink.NewHeatStore(ctx, db, "m", testLogger())
			return err
		}},
		{kind: "grid", tableCount: 1, alterCount: 3, construct: func(ctx context.Context, db *sqlsink.DB) error {
			_, err := sqlsink.NewGridStore(ctx, db, "m", testLogger())
			return err
		}},
		{kind: "gas", tableCount: 1, construct: func(ctx context.Context, db *sqlsink.DB) error {
			_, err := sqlsink.NewGasStore(ctx, db, "m", testLogger())
			return err
		}},
		{kind: "water", tableCount: 1, construct: func(ctx context.Context, db *sqlsink.DB) error {
			_, err := sqlsink.NewWaterStore(ctx, db, "m", testLogger())
			return err
		}},
		{kind: "thermal", tableCount: 1, construct: func(ctx context.Context, db *sqlsink.DB) error {
			_, err := sqlsink.NewThermalStore(ctx, db, "m", testLogger())
			return err
		}},
		{
			kind:       "solar",
			tableCount: 2,
			alterCount: 15,
			keyed:      true,
			construct: func(ctx context.Context, db *sqlsink.DB) error {
				_, err := sqlsink.NewSolarStore(ctx, db, "m", testLogger())
				return err
			},
		},
		{kind: "duco", tableCount: 4, construct: func(ctx context.Context, db *sqlsink.DB) error {
			_, err := sqlsink.NewDucoStore(ctx, db, "m", testLogger())
			return err
		}},
	}
	for _, dc := range dialectCases() {
		for _, sc := range stores {
			t.Run(dc.prefix+"_"+sc.kind, func(t *testing.T) {
				db, mock := testDB(t, dc.dialect)
				component := dc.prefix + "_" + sc.kind + "_m"
				expectMigrationFull(mock, dc, component, sc.tableCount, sc.alterCount)
				if sc.keyed && dc.addKey != nil {
					expectAddKey(mock, dc)
				}
				if err := sc.construct(context.Background(), db); err != nil {
					t.Fatalf("construct: %v", err)
				}
				if metErr := mock.ExpectationsWereMet(); metErr != nil {
					t.Error(metErr)
				}
			})
		}
	}
}

func TestTDEngine_DeviceIsPartOfTheKey(t *testing.T) {
	const nodeKey = "`node_id` INT"
	keys := map[string]string{
		"m_inverters": "`inverter_serial` VARCHAR\\(255\\)",
		"g":           "`serial_no` VARCHAR\\(64\\)",
		"d_node":      nodeKey,
		"d_box_node":  nodeKey,
		"d_valve":     nodeKey,
	}
	db, mock := testDB(t, sqlsink.TDEngineDialect())
	mock.MatchExpectationsInOrder(false)
	for table, key := range keys {
		mock.ExpectExec("CREATE TABLE IF NOT EXISTS " + table + ` \(\s+` + "`ts` TIMESTAMP,\\s+" + key + " PRIMARY KEY,").
			WillReturnResult(sqlmock.NewResult(0, 0))
	}
	for _, component := range []string{"tdengine_solar_m", "tdengine_gas_g", "tdengine_duco_d"} {
		mock.ExpectQuery("SELECT MAX").WithArgs(component).WillReturnRows(sqlmock.NewRows([]string{"v"}))
	}
	for range 24 { // the ledger, tables with one device, added columns, versions
		mock.ExpectExec("meterlogger_schema_migrations|TABLE IF NOT EXISTS (m|d_box_general) |ALTER TABLE m_inverters").
			WillReturnResult(sqlmock.NewResult(0, 0))
	}
	ctx := t.Context()
	if _, err := sqlsink.NewSolarStore(ctx, db, "m", testLogger()); err != nil {
		t.Errorf("NewSolarStore: %v", err)
	}
	if _, err := sqlsink.NewGasStore(ctx, db, "g", testLogger()); err != nil {
		t.Errorf("NewGasStore: %v", err)
	}
	if _, err := sqlsink.NewDucoStore(ctx, db, "d", testLogger()); err != nil {
		t.Errorf("NewDucoStore: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestNewStore_MigrationError(t *testing.T) {
	db, mock := testDB(t, sqlsink.PostgresDialect())
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS meterlogger_schema_migrations").
		WillReturnError(errTest)
	if _, err := sqlsink.NewHeatStore(context.Background(), db, "m", testLogger()); err == nil {
		t.Error("NewHeatStore expected error, got nil")
	}
}

func TestNewStore_HypertableError(t *testing.T) {
	dc := dialectCases()[2]
	db, mock := testDB(t, dc.dialect)
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS meterlogger_schema_migrations").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(dc.versionQuery).
		WithArgs("timescaledb_heat_m").
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SELECT create_hypertable").WillReturnError(errTest)
	if _, err := sqlsink.NewHeatStore(context.Background(), db, "m", testLogger()); err == nil {
		t.Error("NewHeatStore expected hypertable error, got nil")
	}
}
