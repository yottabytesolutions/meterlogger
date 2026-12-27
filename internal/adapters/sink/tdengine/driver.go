package tdengine

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/taosdata/driver-go/v3/taosRestful"
)

var errBinaryParameter = errors.New("tdengine: binary parameters are not supported")

// quotingConnector connects with the TDEngine REST driver and makes parameters
// safe for it. The REST driver puts text into a statement as it is, and writes
// floating point numbers with six decimals.
type quotingConnector struct {
	driver.Connector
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

func newConnector(dsn string) (driver.Connector, error) {
	connector, err := taosRestful.TDengineDriver{}.OpenConnector(dsn)
	if err != nil {
		return nil, fmt.Errorf("tdengine: %w", err)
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

// CheckNamedValue implements driver.NamedValueChecker. The REST driver writes
// a string parameter into the statement without quotes, which is what carries
// the literals that are built here.
func (quotingConn) CheckNamedValue(arg *driver.NamedValue) error {
	value, err := driver.DefaultParameterConverter.ConvertValue(arg.Value)
	if err != nil {
		return err
	}
	switch v := value.(type) {
	case string:
		arg.Value = quote(v)
	case float64:
		arg.Value = strconv.FormatFloat(v, 'g', -1, 64)
	case []byte:
		return errBinaryParameter
	default:
		arg.Value = value
	}
	return nil
}

func quote(text string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(text) + "'"
}
