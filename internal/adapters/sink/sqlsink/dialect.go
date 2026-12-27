package sqlsink

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/schemastore"
)

type migrator interface {
	Migrate(ctx context.Context, component string, migrations []schemastore.Migration) error
}

const (
	typeBigInt = "BIGINT"
	typeInt    = "INT"
	typeDouble = "DOUBLE"
)

// Dialect captures everything that differs between the SQL sink backends.
// Its name doubles as health check name, migration ledger key prefix and
// log message prefix, so it must stay stable for existing deployments.
type Dialect struct {
	name        string
	displayName string
	// driver is the database/sql driver name. Empty for a dialect that connects
	// with OpenConnector.
	driver      string
	placeholder schemastore.PlaceholderStyle
	typeName    func(columnKind) string
	notNull     bool
	quote       quoter
	newMigrator func(db *sql.DB, logger *slog.Logger) migrator
	postCreate  func(ctx context.Context, db *sql.DB, table string) error
	keys        keyModel
	errorCode   func(err error) string
}

// WithErrorCode returns the dialect with the function that reads the server's
// code from a driver error, and returns "" for any other error. The sink
// packages supply it, because sqlsink does not import the drivers. Without it
// a migration fails on duplicate rows instead of removing them.
func (d Dialect) WithErrorCode(code func(err error) string) Dialect {
	d.errorCode = code
	return d
}

func noPostCreate(context.Context, *sql.DB, string) error { return nil }

func noErrorCode(error) string { return "" }

func (d Dialect) placeholders(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		if i > 1 {
			b.WriteByte(',')
		}
		if d.placeholder == schemastore.QuestionPlaceholder {
			b.WriteByte('?')
		} else {
			b.WriteString("$" + strconv.Itoa(i))
		}
	}
	return b.String()
}

func postgresTypeName(k columnKind) string {
	switch k {
	case kindTimestamp:
		return "TIMESTAMPTZ"
	case kindText, kindShortText:
		return "TEXT"
	case kindDouble:
		return "DOUBLE PRECISION"
	case kindBigInt:
		return typeBigInt
	case kindInt:
		return typeInt
	case kindBool:
		return "BOOLEAN"
	}
	panic(fmt.Sprintf("unknown column kind %d", k))
}

func mysqlTypeName(k columnKind) string {
	switch k {
	case kindTimestamp:
		return "DATETIME(6)"
	case kindText:
		return "VARCHAR(255)"
	case kindShortText:
		return "VARCHAR(50)"
	case kindDouble:
		return typeDouble
	case kindBigInt:
		return typeBigInt
	case kindInt:
		return typeInt
	case kindBool:
		return "TINYINT(1)"
	}
	panic(fmt.Sprintf("unknown column kind %d", k))
}

func tdengineTypeName(k columnKind) string {
	switch k {
	case kindTimestamp:
		return "TIMESTAMP"
	case kindText:
		return "NCHAR(255)"
	case kindShortText:
		return "NCHAR(64)"
	case kindDouble:
		return typeDouble
	case kindBigInt:
		return typeBigInt
	case kindInt:
		return typeInt
	case kindBool:
		return "BOOL"
	}
	panic(fmt.Sprintf("unknown column kind %d", k))
}

func newSQLMigrator(placeholder schemastore.PlaceholderStyle) func(db *sql.DB, logger *slog.Logger) migrator {
	return func(db *sql.DB, logger *slog.Logger) migrator {
		return schemastore.NewSQLMigrator(db, placeholder, logger)
	}
}

// PostgresDialect returns the dialect for plain PostgreSQL.
func PostgresDialect() Dialect {
	return Dialect{
		name:        "postgres",
		displayName: "PostgreSQL",
		driver:      "pgx",
		placeholder: schemastore.DollarPlaceholder,
		typeName:    postgresTypeName,
		notNull:     true,
		quote:       `"`,
		newMigrator: newSQLMigrator(schemastore.DollarPlaceholder),
		postCreate:  noPostCreate,
		keys:        uniqueIndex{},
		errorCode:   noErrorCode,
	}
}

// TimescaleDBDialect returns the PostgreSQL dialect with TimescaleDB's
// component keys and a post-create hook that turns tables into hypertables.
func TimescaleDBDialect() Dialect {
	d := PostgresDialect()
	d.name = "timescaledb"
	d.displayName = "TimescaleDB"
	d.postCreate = createHypertable
	return d
}

func createHypertable(ctx context.Context, db *sql.DB, table string) error {
	// table name comes from config, not user HTTP input.
	_, err := db.ExecContext(
		ctx,
		fmt.Sprintf(`SELECT create_hypertable('%s', 'ts', if_not_exists => TRUE)`, table),
	)
	return err
}

// MySQLDialect returns the dialect for MySQL.
func MySQLDialect() Dialect {
	return Dialect{
		name:        "mysql",
		displayName: "MySQL",
		driver:      "mysql",
		placeholder: schemastore.QuestionPlaceholder,
		typeName:    mysqlTypeName,
		notNull:     true,
		quote:       "`",
		newMigrator: newSQLMigrator(schemastore.QuestionPlaceholder),
		postCreate:  noPostCreate,
		keys:        uniqueKey{},
		errorCode:   noErrorCode,
	}
}

// TDEngineDialect returns the dialect for TDEngine via its REST driver.
func TDEngineDialect() Dialect {
	return Dialect{
		name:        "tdengine",
		displayName: "TDEngine",
		driver:      "",
		placeholder: schemastore.QuestionPlaceholder,
		typeName:    tdengineTypeName,
		notNull:     false,
		quote:       "`",
		newMigrator: func(db *sql.DB, logger *slog.Logger) migrator {
			return schemastore.NewTDEngineMigrator(db, logger)
		},
		postCreate: noPostCreate,
		keys:       compositeKey{},
		errorCode:  noErrorCode,
	}
}
