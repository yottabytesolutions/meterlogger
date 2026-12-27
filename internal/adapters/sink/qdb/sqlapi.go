package qdb

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const sqlRequestTimeout = 10 * time.Second

// replaceRowsByKey makes a new row replace the one with the same timestamp and
// symbol. It creates the table if needed; ILP adds the other columns. Writing
// works without the HTTP API too, but then a repeated reading adds a row.
func (c *DBClient) replaceRowsByKey(ctx context.Context, table, symbol string) {
	api := newSQLAPI(c.cfg)
	for _, statement := range []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS "%s" (timestamp TIMESTAMP, %s SYMBOL)
			TIMESTAMP(timestamp) PARTITION BY DAY WAL`, table, symbol),
		fmt.Sprintf(`ALTER TABLE "%s" DEDUP ENABLE UPSERT KEYS(timestamp, %s)`, table, symbol),
	} {
		if _, err := api.query(ctx, statement); err != nil {
			c.logger.WarnContext(ctx, "questdb: cannot prevent duplicate rows",
				slog.String("table", table), slog.Any("error", err))
			return
		}
	}
}

// sqlAPI runs SQL over the HTTP API of QuestDB. ILP can only append rows.
type sqlAPI struct {
	address  string
	user     string
	password string
	client   *http.Client
}

func newSQLAPI(cfg Config) *sqlAPI {
	return &sqlAPI{
		address:  net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.HTTPPort)),
		user:     cfg.User,
		password: cfg.Password,
		client:   &http.Client{Timeout: sqlRequestTimeout},
	}
}

// query runs one SQL statement and returns its rows.
func (a *sqlAPI) query(ctx context.Context, sql string) ([][]json.RawMessage, error) {
	address := url.URL{
		Scheme: "http", Host: a.address, Path: "/exec", RawQuery: url.Values{"query": {sql}}.Encode(),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("questdb: build request: %w", err)
	}
	req.SetBasicAuth(a.user, a.password)
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("questdb: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	var result struct {
		Dataset [][]json.RawMessage `json:"dataset"`
		Error   string              `json:"error"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("questdb: status %s: %w", resp.Status, err)
	}
	if resp.StatusCode != http.StatusOK || result.Error != "" {
		return nil, fmt.Errorf("questdb: status %s: %s", resp.Status, result.Error)
	}
	return result.Dataset, nil
}

func scan(row []json.RawMessage, targets ...any) error {
	if len(row) != len(targets) {
		return fmt.Errorf("questdb: row has %d columns, want %d", len(row), len(targets))
	}
	for i, target := range targets {
		if err := json.Unmarshal(row[i], target); err != nil {
			return fmt.Errorf("questdb: column %d: %w", i, err)
		}
	}
	return nil
}

func quote(literal string) string {
	return "'" + strings.ReplaceAll(literal, "'", "''") + "'"
}
