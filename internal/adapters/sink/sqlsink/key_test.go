package sqlsink_test

import (
	"errors"
	"io"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/sqlsink"
)

// keyCase holds what a dialect does to put the key on the existing table m.
type keyCase struct {
	dialectCase

	duplicateRows error
	lockTimeout   error
	// expectDeduplicate expects the statements that follow duplicateRows.
	expectDeduplicate func(mock sqlmock.Sqlmock)
	// expectKeyed expects the statements for a table that an earlier run gave
	// its key.
	expectKeyed func(mock sqlmock.Sqlmock, table, device string)
}

func expectExecs(mock sqlmock.Sqlmock, statements ...string) {
	for _, statement := range statements {
		mock.ExpectExec(statement).WillReturnResult(sqlmock.NewResult(0, 0))
	}
}

func keyCases() []keyCase {
	postgres := keyCase{
		duplicateRows: serverError("23505"),
		lockTimeout:   serverError("55P03"),
		expectDeduplicate: func(mock sqlmock.Sqlmock) {
			mock.ExpectBegin()
			expectExecs(mock, "DELETE FROM m older USING m newer", postgresAddKey("m", colSerialNo))
			mock.ExpectCommit()
		},
		expectKeyed: func(mock sqlmock.Sqlmock, table, device string) {
			expectExecs(mock, postgresAddKey(table, device))
		},
	}
	mysql := keyCase{
		duplicateRows: serverError("1062"),
		lockTimeout:   serverError("1205"),
		expectDeduplicate: func(mock sqlmock.Sqlmock) {
			expectExecs(
				mock,
				"DROP TABLE IF EXISTS m_keyed$",
				"CREATE TABLE m_keyed LIKE m",
				"ALTER TABLE m_keyed ADD UNIQUE KEY m_key \\(`ts`, `serial_no`\\)",
				`REPLACE INTO m_keyed SELECT \* FROM m`,
				"RENAME TABLE m TO m_unkeyed, m_keyed TO m",
				"DROP TABLE IF EXISTS m_unkeyed",
			)
		},
		expectKeyed: func(mock sqlmock.Sqlmock, table, device string) {
			mock.ExpectExec(mysqlAddKey(table, device)).WillReturnError(serverError("1061"))
			expectExecs(mock, "DROP TABLE IF EXISTS "+table+"_unkeyed")
		},
	}
	byPrefix := map[string]keyCase{postgresPrefix: postgres, timescalePrefix: postgres, mysqlPrefix: mysql}
	var cases []keyCase
	for _, dc := range dialectCases() {
		if kc, ok := byPrefix[dc.prefix]; ok {
			kc.dialectCase = dc
			cases = append(cases, kc)
		}
	}
	return cases
}

func expectRecorded(mock sqlmock.Sqlmock) {
	mock.ExpectExec("INSERT INTO meterlogger_schema_migrations").WillReturnResult(sqlmock.NewResult(1, 1))
}

func TestAddKey_RemovesDuplicates(t *testing.T) {
	for _, kc := range keyCases() {
		t.Run(kc.prefix, func(t *testing.T) {
			db, mock := testDB(t, kc.dialect)
			expectMigrationAppliedAt(mock, kc.dialectCase, kc.prefix+"_heat_m", 1)
			mock.ExpectExec(kc.addKey("m", colSerialNo)).WillReturnError(kc.duplicateRows)
			kc.expectDeduplicate(mock)
			expectRecorded(mock)
			if _, err := sqlsink.NewHeatStore(t.Context(), db, "m", testLogger()); err != nil {
				t.Errorf("NewHeatStore: %v", err)
			}
			if metErr := mock.ExpectationsWereMet(); metErr != nil {
				t.Error(metErr)
			}
		})
	}
}

// TestAddKey_KeepsRowsOnOtherErrors proves that only duplicate rows start the
// removal of rows. sqlmock fails any statement that is not expected.
func TestAddKey_KeepsRowsOnOtherErrors(t *testing.T) {
	for _, kc := range keyCases() {
		failures := map[string]error{
			"lock timeout":    kc.lockTimeout,
			"connection lost": io.ErrUnexpectedEOF,
		}
		for name, failure := range failures {
			t.Run(kc.prefix+"/"+name, func(t *testing.T) {
				db, mock := testDB(t, kc.dialect)
				expectMigrationAppliedAt(mock, kc.dialectCase, kc.prefix+"_heat_m", 1)
				mock.ExpectExec(kc.addKey("m", colSerialNo)).WillReturnError(failure)
				if _, err := sqlsink.NewHeatStore(t.Context(), db, "m", testLogger()); !errors.Is(err, failure) {
					t.Errorf("NewHeatStore error = %v, want %v", err, failure)
				}
				if metErr := mock.ExpectationsWereMet(); metErr != nil {
					t.Error(metErr)
				}
			})
		}
	}
}

// TestAddKey_RunsAgainAfterPartialFailure fails on the second of two tables,
// which leaves the version unrecorded, and migrates again.
func TestAddKey_RunsAgainAfterPartialFailure(t *testing.T) {
	const inverters = "m_inverters"
	for _, kc := range keyCases() {
		t.Run(kc.prefix, func(t *testing.T) {
			db, mock := testDB(t, kc.dialect)
			component := kc.prefix + "_solar_m"

			expectMigrationAppliedAt(mock, kc.dialectCase, component, 2)
			expectExecs(mock, kc.addKey("m", "envoy_serial"))
			mock.ExpectExec(kc.addKey(inverters, "inverter_serial")).WillReturnError(errTest)
			if _, err := sqlsink.NewSolarStore(t.Context(), db, "m", testLogger()); !errors.Is(err, errTest) {
				t.Fatalf("first NewSolarStore error = %v, want %v", err, errTest)
			}

			expectMigrationAppliedAt(mock, kc.dialectCase, component, 2)
			kc.expectKeyed(mock, "m", "envoy_serial")
			expectExecs(mock, kc.addKey(inverters, "inverter_serial"))
			expectRecorded(mock)
			if _, err := sqlsink.NewSolarStore(t.Context(), db, "m", testLogger()); err != nil {
				t.Errorf("second NewSolarStore: %v", err)
			}
			if metErr := mock.ExpectationsWereMet(); metErr != nil {
				t.Error(metErr)
			}
		})
	}
}

func TestAddKey_RollsBack(t *testing.T) {
	kc := keyCases()[0]
	db, mock := testDB(t, kc.dialect)
	expectMigrationAppliedAt(mock, kc.dialectCase, "postgres_heat_m", 1)
	mock.ExpectExec("CREATE UNIQUE INDEX").WillReturnError(kc.duplicateRows)
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM m").WillReturnError(errTest)
	mock.ExpectRollback()
	if _, err := sqlsink.NewHeatStore(t.Context(), db, "m", testLogger()); !errors.Is(err, errTest) {
		t.Errorf("NewHeatStore error = %v, want %v", err, errTest)
	}
	if metErr := mock.ExpectationsWereMet(); metErr != nil {
		t.Error(metErr)
	}
}

// TestAddKey_WithoutErrorCode proves that a dialect that cannot read error
// codes fails on duplicate rows instead of removing rows.
func TestAddKey_WithoutErrorCode(t *testing.T) {
	kc := keyCases()[0]
	db, mock := testDB(t, sqlsink.PostgresDialect())
	expectMigrationAppliedAt(mock, kc.dialectCase, "postgres_heat_m", 1)
	mock.ExpectExec("CREATE UNIQUE INDEX").WillReturnError(kc.duplicateRows)
	_, err := sqlsink.NewHeatStore(t.Context(), db, "m", testLogger())
	if !errors.Is(err, kc.duplicateRows) {
		t.Errorf("NewHeatStore error = %v, want %v", err, kc.duplicateRows)
	}
	if metErr := mock.ExpectationsWereMet(); metErr != nil {
		t.Error(metErr)
	}
}
