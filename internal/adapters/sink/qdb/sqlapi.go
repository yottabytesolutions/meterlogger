package qdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	sqlRequestTimeout   = 10 * time.Second
	maxSQLResponseBytes = 16 << 20
)

var errNoAnswer = errors.New("no answer from the HTTP API")

// sqlAPI runs SQL over the HTTP API of QuestDB. ILP can only append rows.
type sqlAPI struct {
	address  string
	user     string
	password string
	client   *http.Client
	logger   *slog.Logger
}

func newSQLAPI(cfg Config, logger *slog.Logger) *sqlAPI {
	return &sqlAPI{
		address:  net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.HTTPPort)),
		user:     cfg.User,
		password: cfg.Password,
		client:   &http.Client{Timeout: sqlRequestTimeout},
		logger:   logger,
	}
}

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
		return nil, fmt.Errorf("questdb: %w: %w", errNoAnswer, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			a.logger.WarnContext(ctx, "questdb: failed to close response", slog.Any("error", closeErr))
		}
	}()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSQLResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("questdb: %w: read response: %w", errNoAnswer, err)
	}
	if len(body) > maxSQLResponseBytes {
		return nil, fmt.Errorf("questdb: response exceeds %d bytes", maxSQLResponseBytes)
	}
	var result struct {
		Dataset [][]json.RawMessage `json:"dataset"`
		Error   string              `json:"error"`
	}
	if err = json.Unmarshal(body, &result); err != nil {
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
