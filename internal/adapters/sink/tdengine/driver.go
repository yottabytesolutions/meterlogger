package tdengine

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"strings"

	"github.com/taosdata/driver-go/v3/taosRestful"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/sqlsink"
)

func init() { //nolint:gochecknoinits // database/sql drivers register themselves
	sql.Register(sqlsink.TDEngineDriver, quotingDriver{})
}

// quotingDriver is the TDEngine REST driver with quoted text parameters. The
// REST driver puts text into a statement as it is.
type quotingDriver struct {
	taosRestful.TDengineDriver
}

// restConn holds what database/sql uses of a REST connection.
type restConn interface {
	driver.Conn
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
}

type quotingConn struct {
	restConn
}

type quotingConnector struct {
	driver.Connector
}

// Open implements driver.Driver.
func (d quotingDriver) Open(dsn string) (driver.Conn, error) {
	connector, err := d.OpenConnector(dsn)
	if err != nil {
		return nil, err
	}
	return connector.Connect(context.Background())
}

// OpenConnector implements driver.DriverContext.
func (d quotingDriver) OpenConnector(dsn string) (driver.Connector, error) {
	connector, err := d.TDengineDriver.OpenConnector(dsn)
	if err != nil {
		return nil, err
	}
	return quotingConnector{connector}, nil
}

// Connect implements driver.Connector.
func (c quotingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	rest, ok := conn.(restConn)
	if !ok {
		return nil, fmt.Errorf("unexpected TDEngine connection %T", conn)
	}
	return quotingConn{rest}, nil
}

// CheckNamedValue implements driver.NamedValueChecker.
func (quotingConn) CheckNamedValue(arg *driver.NamedValue) error {
	value, err := driver.DefaultParameterConverter.ConvertValue(arg.Value)
	if err != nil {
		return err
	}
	if text, ok := value.(string); ok {
		value = quote(text)
	}
	arg.Value = value
	return nil
}

func quote(text string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(text) + "'"
}
