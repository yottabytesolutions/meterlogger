package enphase

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCloudLogin_Token(t *testing.T) {
	issued := yearToken(t)
	cloud := &fakeCloud{issue: func() string { return issued }}

	got, err := cloud.login(testLogger()).token(t.Context())
	if err != nil || got != issued {
		t.Fatalf("token() = %q, %v, want the issued token", got, err)
	}
	if want := (sessionRequest{User: sessionUser{Email: testUser, Password: testPassword}}); cloud.lastSession != want {
		t.Errorf("login request = %+v, want %+v", cloud.lastSession, want)
	}
	want := tokenRequest{SessionID: testSessionID, SerialNum: testSerial, Username: testUser}
	if cloud.lastToken != want {
		t.Errorf("token request = %+v, want %+v", cloud.lastToken, want)
	}
}

func TestCloudLogin_Failures(t *testing.T) {
	issued := yearToken(t)
	tests := []struct {
		name        string
		cloud       *fakeCloud
		wantMessage string
		wantStatus  int
	}{
		{
			"blocked address answers with a page that is not JSON",
			&fakeCloud{loginStatus: http.StatusNotAcceptable},
			"Enphase blocks logins from this address or account (HTTP 406 on login)", http.StatusNotAcceptable,
		},
		{
			"too many requests",
			&fakeCloud{loginStatus: http.StatusTooManyRequests},
			"Enphase blocks logins from this address or account (HTTP 429 on login)", http.StatusTooManyRequests,
		},
		{
			"wrong password",
			&fakeCloud{loginStatus: http.StatusUnauthorized},
			"enphase login failed with HTTP 401", http.StatusUnauthorized,
		},
		{
			"entrez refuses",
			&fakeCloud{tokenStatus: http.StatusForbidden},
			"enphase token request failed with HTTP 403", http.StatusForbidden,
		},
		{"answer without a session id", &fakeCloud{loginBody: `{}`}, "holds no session_id", 0},
		{"answer that is not JSON", &fakeCloud{loginBody: testSessionID}, "holds no session_id", 0},
		{
			"answer beyond the size limit",
			&fakeCloud{loginBody: strings.Repeat(" ", maxCloudResponseBytes+1)},
			"exceeds", 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.cloud.issue = func() string { return issued }

			_, err := tt.cloud.login(testLogger()).token(t.Context())

			if err == nil || !strings.Contains(err.Error(), tt.wantMessage) {
				t.Fatalf("token() error = %v, want it to contain %q", err, tt.wantMessage)
			}
			assertNoSecret(t, "error", err.Error(), issued)
			answer, isAnswer := errors.AsType[*loginError](err)
			if isAnswer != (tt.wantStatus != 0) || (isAnswer && answer.status != tt.wantStatus) {
				t.Errorf("error = %#v, want a loginError with status %d", err, tt.wantStatus)
			}
		})
	}
}

func TestCloudLogin_ReportsRetryAfter(t *testing.T) {
	cloud := &fakeCloud{loginStatus: http.StatusTooManyRequests, retryAfter: "600"}
	before := time.Now()

	_, err := cloud.login(testLogger()).token(t.Context())

	answer, ok := errors.AsType[*loginError](err)
	if !ok {
		t.Fatalf("error = %v, want a loginError", err)
	}
	if wait := answer.retryAfter.Sub(before); wait < 10*time.Minute || wait > 11*time.Minute {
		t.Errorf("retryAfter is %s from now, want 10 minutes", wait)
	}
}

func TestCloudLogin_TransportError(t *testing.T) {
	login := (&fakeCloud{}).login(testLogger())
	login.http = &http.Client{Transport: failingTransport{}}

	_, err := login.token(t.Context())

	if !errors.Is(err, errTransport) {
		t.Fatalf("token() error = %v, want the transport error", err)
	}
	assertNoSecret(t, "error", err.Error())
}

var errTransport = errors.New("no route to host")

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, errTransport }

func TestNewCloudLogin_TargetsEnphaseAndVerifiesTLS(t *testing.T) {
	login := newCloudLogin(LoginConfig{User: testUser, Password: testPassword, Serial: testSerial}, testLogger())
	if login.loginURL != enlightenLoginURL || login.tokenURL != entrezTokenURL {
		t.Errorf("urls = %s, %s", login.loginURL, login.tokenURL)
	}
	if login.user != testUser || login.password != testPassword || login.serial != testSerial {
		t.Errorf("login = %+v, want the configured account", login)
	}

	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	login.loginURL = server.URL
	_, err := login.token(t.Context())
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); !ok {
		t.Errorf("error = %v, want a certificate verification error", err)
	}
}

func TestGateway_AcceptsSelfSignedTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()

	body, err := newGateway(server.URL, testLogger()).get(t.Context(), "/", testBearer)
	if err != nil || string(body) != "{}" {
		t.Errorf("get() = %q, %v, want the answer of the self-signed gateway", body, err)
	}
}

// A redirected POST would carry the password to wherever Enphase, or
// something in between, points.
func TestCloudLogin_DoesNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				http.Redirect(w, r, "/login", status)
			}))
			defer server.Close()
			login := newCloudLogin(
				LoginConfig{User: testUser, Password: testPassword, Serial: testSerial},
				testLogger(),
			)
			login.loginURL, login.tokenURL = server.URL+"/login", server.URL+testTokensPath

			_, err := login.token(t.Context())

			answer, ok := errors.AsType[*loginError](err)
			if !ok || answer.status != status {
				t.Errorf("token() error = %v, want the redirect as a failed login", err)
			}
			if requests != 1 {
				t.Errorf("requests = %d, want exactly 1", requests)
			}
		})
	}
}

func TestNeverConnected(t *testing.T) {
	dial := &net.OpError{Op: dialOperation, Err: os.ErrDeadlineExceeded}
	dns := &net.DNSError{Err: "no such host", Name: "enlighten.enphaseenergy.com", IsNotFound: true}
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"name does not resolve", dns, true},
		{"dial refused or timed out", dial, true},
		{"dial error from the http client", &url.Error{Op: "Post", URL: enlightenLoginURL, Err: dial}, true},
		{"name error inside a dial", &net.OpError{Op: dialOperation, Err: dns}, true},
		{"wrapped dial error", fmt.Errorf("send enphase login: %w", dial), true},
		{"connection reset while reading", &net.OpError{Op: "read", Err: errors.New("connection reset")}, false},
		{"write on an open connection", &net.OpError{Op: "write", Err: errors.New("broken pipe")}, false},
		{"request timed out", &url.Error{Op: "Post", URL: enlightenLoginURL, Err: context.DeadlineExceeded}, false},
		{"cancelled", context.Canceled, false},
		{"certificate not trusted", &tls.CertificateVerificationError{Err: errors.New("unknown authority")}, false},
		{"answer with a status", &loginError{step: stepSession, status: http.StatusNotAcceptable}, false},
		{"unreadable answer", errors.New("enphase login answer holds no session_id"), false},
		{"no error", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := neverConnected(tt.err); got != tt.want {
				t.Errorf("neverConnected(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}

func TestCloudLogin_RefusedConnectionIsUnsent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	login := newCloudLogin(LoginConfig{}, testLogger())
	login.loginURL = server.URL
	server.Close()

	_, err := login.token(t.Context())

	if _, unsent := errors.AsType[*unsentLoginError](err); !unsent || !neverConnected(err) {
		t.Errorf("token() error = %v, want it recognised as not sent", err)
	}
}

// Only the first request can be "not sent": after it, Enlighten has counted
// the login.
func TestCloudLogin_OnlyTheFirstRequestCanBeUnsent(t *testing.T) {
	dial := &net.OpError{Op: dialOperation, Err: errors.New("connection refused")}
	tests := []struct {
		name       string
		path       string
		wantUnsent bool
		wantLogins int
	}{
		{"no connection for the login", "/login/login.json", true, 0},
		{"no connection for the token request", testTokensPath, false, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cloud := &fakeCloud{dialErr: dial, dialErrPath: tt.path}

			_, err := cloud.login(testLogger()).token(t.Context())

			if _, unsent := errors.AsType[*unsentLoginError](err); unsent != tt.wantUnsent || !errors.Is(err, dial) {
				t.Errorf("token() error = %v, want unsent = %t", err, tt.wantUnsent)
			}
			if got := cloud.loginCount(); got != tt.wantLogins {
				t.Errorf("logins = %d, want %d", got, tt.wantLogins)
			}
		})
	}
}
