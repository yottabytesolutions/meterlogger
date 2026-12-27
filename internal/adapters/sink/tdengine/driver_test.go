package tdengine

import (
	"database/sql"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/sink/sqlsink"
)

func TestDriver_QuotesText(t *testing.T) {
	var statement string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		statement = string(body)
		_, _ = io.WriteString(w, `{"code":0,"column_meta":[["affected_rows","INT",4]],"data":[[1]],"rows":1}`)
	}))
	defer server.Close()
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open(
		sqlsink.TDEngineDriver,
		buildDSN(Config{Host: host, Port: portNumber, User: "root", Password: "taosdata", Database: "m"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	_, err = db.ExecContext(t.Context(), "INSERT INTO m VALUES (?, ?, ?, ?)", `it's a \ test?`, 5, true, nil)
	if err != nil {
		t.Fatal(err)
	}

	if want := `INSERT INTO m VALUES ('it\'s a \\ test?', 5, 1, NULL)`; statement != want {
		t.Errorf("statement = %s, want %s", statement, want)
	}
}
