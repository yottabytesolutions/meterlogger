package enphase

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	testUser      = "owner@example.com"
	testPassword  = "password-s3cret"
	testSessionID = "session-s3cret"
	testSerial    = "122140012345"
	testEnvoyURL  = "https://envoy.test"

	testTokensPath = "/tokens"
)

func signedToken(t *testing.T, issuedAt, expiresAt time.Time) string {
	t.Helper()
	claims := jwt.RegisteredClaims{Subject: testSerial}
	if !issuedAt.IsZero() {
		claims.IssuedAt = jwt.NewNumericDate(issuedAt)
	}
	if !expiresAt.IsZero() {
		claims.ExpiresAt = jwt.NewNumericDate(expiresAt)
	}
	raw, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("test-key"))
	if err != nil {
		t.Fatalf("sign test token: %v", err)
	}
	return raw
}

// heldToken is a token as the state holds it.
func heldToken(t *testing.T, raw string) gatewayToken {
	t.Helper()
	token, err := parseGatewayToken(raw, time.Time{})
	if err != nil {
		t.Fatalf("parse test token: %v", err)
	}
	return token
}

// yearToken is what Enphase gives an owner: valid for a year from now.
func yearToken(t *testing.T) string {
	t.Helper()
	return signedToken(t, time.Now(), time.Now().AddDate(1, 0, 0))
}

// handlerTransport serves requests in memory. Unlike a socket it works inside
// a synctest bubble.
type handlerTransport struct{ handler http.Handler }

func (h handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	h.handler.ServeHTTP(recorder, req)
	return recorder.Result(), nil
}

// fakeCloud stands in for Enlighten and Entrez. Tests never reach the real
// endpoints.
type fakeCloud struct {
	mu          sync.Mutex
	logins      int
	dialErr     error
	dialErrPath string
	hang        bool
	loginStatus int
	loginBody   string
	retryAfter  string
	tokenStatus int
	issue       func() string
	lastSession sessionRequest
	lastToken   tokenRequest
}

func (c *fakeCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.URL.Path == testTokensPath {
		c.serveToken(w, r)
		return
	}
	c.logins++
	if err := json.NewDecoder(r.Body).Decode(&c.lastSession); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if c.retryAfter != "" {
		w.Header().Set("Retry-After", c.retryAfter)
	}
	if c.loginStatus != 0 && c.loginStatus != http.StatusOK {
		w.WriteHeader(c.loginStatus)
		_, _ = io.WriteString(w, "<html>"+testSessionID+"</html>")
		return
	}
	body := c.loginBody
	if body == "" {
		body = `{"session_id":"` + testSessionID + `"}`
	}
	_, _ = io.WriteString(w, body)
}

func (c *fakeCloud) serveToken(w http.ResponseWriter, r *http.Request) {
	if err := json.NewDecoder(r.Body).Decode(&c.lastToken); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if c.tokenStatus != 0 && c.tokenStatus != http.StatusOK {
		w.WriteHeader(c.tokenStatus)
		_, _ = io.WriteString(w, c.issue())
		return
	}
	_, _ = io.WriteString(w, c.issue())
}

// RoundTrip serves a request in memory. dialErr stands for a cloud that
// cannot be reached, on every path or only on dialErrPath. hang stands for a
// cloud that accepts the login and never answers.
func (c *fakeCloud) RoundTrip(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	dialErr, hang := c.dialErr, c.hang
	if c.dialErrPath != "" && req.URL.Path != c.dialErrPath {
		dialErr = nil
	}
	if hang {
		c.logins++
	}
	c.mu.Unlock()
	if dialErr != nil {
		return nil, dialErr
	}
	if hang {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	return handlerTransport{c}.RoundTrip(req)
}

func (c *fakeCloud) set(change func(*fakeCloud)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(c)
}

func (c *fakeCloud) loginCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.logins
}

func (c *fakeCloud) login(logger *slog.Logger) cloudLogin {
	return cloudLogin{ //nolint:gosec // G101: test credentials
		http:     &http.Client{Transport: c},
		loginURL: "https://cloud.test/login/login.json",
		tokenURL: "https://cloud.test/tokens",
		user:     testUser,
		password: testPassword,
		serial:   testSerial,
		logger:   logger,
	}
}

// blockedCloud answers every login the way Enphase does for a blocked address.
func blockedCloud() *fakeCloud {
	return &fakeCloud{loginStatus: http.StatusNotAcceptable}
}

// lockedBuffer collects log output from more than one goroutine.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) count(text string) int {
	return strings.Count(b.String(), text)
}

func capturedLogger() (*slog.Logger, *lockedBuffer) {
	out := &lockedBuffer{}
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug})), out
}

func assertNoSecret(t *testing.T, where, text string, secrets ...string) {
	t.Helper()
	for _, secret := range append(secrets, testPassword, testSessionID) {
		if strings.Contains(text, secret) {
			t.Errorf("%s contains the secret %q: %s", where, secret, text)
		}
	}
}

// fakeTokens records what the reader reports about its token.
type fakeTokens struct {
	token    string
	err      error
	rejected []string
	accepted int
}

func (f *fakeTokens) Token(context.Context) (string, error) { return f.token, f.err }

func (f *fakeTokens) Rejected(_ context.Context, token string) {
	f.rejected = append(f.rejected, token)
}

func (f *fakeTokens) Accepted(context.Context) { f.accepted++ }

// memoryState is a token file that lives in memory. It can refuse to save
// from a given save on, and refuse to load.
type memoryState struct {
	mu       sync.Mutex
	state    tokenState
	saves    int
	failFrom int
	saveErr  error
	loadErr  error
}

func (*memoryState) Lock(context.Context) (func() error, error) {
	return func() error { return nil }, nil
}

func (m *memoryState) Load() (tokenState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state, m.loadErr
}

func (m *memoryState) Save(state tokenState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saves++
	if m.failFrom != 0 && m.saves >= m.failFrom {
		return m.saveErr
	}
	m.state = state
	return nil
}

func (m *memoryState) failNextSaves(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failFrom, m.saveErr = m.saves+1, err
}

func (m *memoryState) failLoads(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadErr = err
}

func (m *memoryState) stored() tokenState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *memoryState) saveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.saves
}

// atPresent moves the fake clock of a synctest bubble to the present. It
// starts in 2000, which the code does not trust.
func atPresent() {
	time.Sleep(time.Until(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)))
}

// fakeEnvoy answers like a gateway with one inverter channel, for the tokens
// that accept lets through.
type fakeEnvoy struct {
	accept func(token string) bool
}

func (e fakeEnvoy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !e.accept(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	answers := map[string]string{
		"/production.json":             `{"production":[{"type":"inverters","activeCount":1,"wNow":100}]}`,
		"/inventory.json":              `[]`,
		"/api/v1/production/inverters": `[]`,
		"/ivp/pdm/device_data":         `{}`,
	}
	_, _ = io.WriteString(w, answers[r.URL.Path])
}

func testReader(tokens TokenSource, envoy http.Handler) *EnvoyReader {
	reader := NewEnvoyReader(Config{EnvoyURL: testEnvoyURL, Serial: testSerial}, tokens, testLogger())
	reader.gateway.http = &http.Client{Transport: handlerTransport{envoy}}
	return reader
}
