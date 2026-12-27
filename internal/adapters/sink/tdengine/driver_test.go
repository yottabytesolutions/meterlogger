package tdengine

import (
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

// openRecording connects to a server that records the last statement it
// received.
func openRecording(t *testing.T) (*sql.DB, *string) {
	t.Helper()
	var statement string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read statement: %v", err)
		}
		statement = string(body)
		_, err = io.WriteString(w, `{"code":0,"column_meta":[["affected_rows","INT",4]],"data":[[1]],"rows":1}`)
		if err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	connector, err := newConnector(
		buildDSN(Config{Host: host, Port: portNumber, User: "root", Password: "taosdata", Database: "m"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(connector)
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})
	return db, &statement
}

func TestConnector_WritesParameters(t *testing.T) {
	tests := []struct {
		name string
		arg  any
		want string
	}{
		{name: "text is quoted and escaped", arg: `it's a \ test?`, want: `'it\'s a \\ test?'`},
		{name: "integer", arg: 5, want: "5"},
		{name: "boolean", arg: true, want: "1"},
		{name: "null", arg: nil, want: "NULL"},
		{name: "float keeps every digit", arg: 0.1234567890123, want: "0.1234567890123"},
		{name: "small float", arg: 1.5e-9, want: "1.5e-09"},
		{name: "large float", arg: 1.25e21, want: "1.25e+21"},
		{name: "float32", arg: float32(0.5), want: "0.5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, statement := openRecording(t)
			if _, err := db.ExecContext(t.Context(), "INSERT INTO m VALUES (?)", tt.arg); err != nil {
				t.Fatal(err)
			}
			if want := "INSERT INTO m VALUES (" + tt.want + ")"; *statement != want {
				t.Errorf("statement = %s, want %s", *statement, want)
			}
		})
	}
}

func TestConnector_RejectsBinary(t *testing.T) {
	db, statement := openRecording(t)
	_, err := db.ExecContext(t.Context(), "INSERT INTO m VALUES (?)", []byte("' OR 1"))
	if !errors.Is(err, errBinaryParameter) {
		t.Errorf("error = %v, want %v", err, errBinaryParameter)
	}
	if *statement != "" {
		t.Errorf("statement %s reached the server", *statement)
	}
}

func TestNewConnector_InvalidDSN(t *testing.T) {
	if _, err := newConnector("not a dsn"); err == nil {
		t.Error("newConnector expected an error, got nil")
	}
}
