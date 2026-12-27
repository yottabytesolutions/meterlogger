package enphase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

const (
	enlightenLoginURL = "https://enlighten.enphaseenergy.com/login/login.json"
	//nolint:gosec // G101: an API endpoint, not a credential
	entrezTokenURL = "https://entrez.enphaseenergy.com/tokens"

	maxCloudResponseBytes = 1 << 20

	stepSession = "login"
	stepToken   = "token request"
)

// LoginConfig holds the Enlighten account that may request a token for one
// gateway. TokenFile keeps the token across restarts; empty keeps it in memory.
type LoginConfig struct {
	User      string
	Password  string
	Serial    string
	TokenFile string
}

type sessionRequest struct {
	User sessionUser `json:"user"`
}

type sessionUser struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type sessionResponse struct {
	SessionID string `json:"session_id"`
}

type tokenRequest struct {
	SessionID string `json:"session_id"`
	SerialNum string `json:"serial_num"`
	Username  string `json:"username"`
}

// loginError is an answer of the Enphase cloud that carries no token. It never
// holds the response body: that can contain a session id or a token.
type loginError struct {
	step       string
	status     int
	retryAfter time.Time
}

func (e *loginError) Error() string {
	if e.status == http.StatusNotAcceptable || e.status == http.StatusTooManyRequests {
		return fmt.Sprintf("Enphase blocks logins from this address or account (HTTP %d on %s)", e.status, e.step)
	}
	return fmt.Sprintf("enphase %s failed with HTTP %d", e.step, e.status)
}

// cloudLogin requests a gateway token from the Enphase cloud in two steps: an
// Enlighten login for a session id, then Entrez for the token.
type cloudLogin struct {
	http     *http.Client
	loginURL string
	tokenURL string
	user     string
	password string
	serial   string
	logger   *slog.Logger
}

func newCloudLogin(cfg LoginConfig, logger *slog.Logger) cloudLogin {
	return cloudLogin{
		http:     &http.Client{Timeout: httpClientTimeout},
		loginURL: enlightenLoginURL,
		tokenURL: entrezTokenURL,
		user:     cfg.User,
		password: cfg.Password,
		serial:   cfg.Serial,
		logger:   logger,
	}
}

func (c cloudLogin) token(ctx context.Context) (string, error) {
	sessionID, err := c.sessionID(ctx)
	if err != nil {
		return "", err
	}
	request, err := json.Marshal(tokenRequest{SessionID: sessionID, SerialNum: c.serial, Username: c.user})
	if err != nil {
		return "", fmt.Errorf("encode enphase token request: %w", err)
	}
	token, err := c.post(ctx, stepToken, c.tokenURL, request)
	return string(token), err
}

func (c cloudLogin) sessionID(ctx context.Context) (string, error) {
	request, err := json.Marshal(sessionRequest{User: sessionUser{Email: c.user, Password: c.password}})
	if err != nil {
		return "", fmt.Errorf("encode enphase login: %w", err)
	}
	body, err := c.post(ctx, stepSession, c.loginURL, request)
	if err != nil {
		return "", err
	}
	var session sessionResponse
	if err = json.Unmarshal(body, &session); err != nil || session.SessionID == "" {
		return "", errors.New("enphase login answer holds no session_id")
	}
	return session.SessionID, nil
}

func (c cloudLogin) post(ctx context.Context, step, url string, payload []byte) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build enphase %s: %w", step, err)
	}
	request.Header.Set("Content-Type", "application/json")

	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("send enphase %s: %w", step, err)
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			c.logger.WarnContext(ctx, "failed to close enphase cloud response", slog.Any("error", closeErr))
		}
	}()

	if response.StatusCode != http.StatusOK {
		return nil, &loginError{
			step:       step,
			status:     response.StatusCode,
			retryAfter: retryAfter(response.Header.Get("Retry-After"), time.Now()),
		}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxCloudResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read enphase %s answer: %w", step, err)
	}
	if len(body) > maxCloudResponseBytes {
		return nil, fmt.Errorf("enphase %s answer exceeds %d bytes", step, maxCloudResponseBytes)
	}
	return body, nil
}
