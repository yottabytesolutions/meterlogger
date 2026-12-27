package enphase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

//nolint:gosec // G101: names configuration keys, holds no credential
const tokenFileAdvice = "set Enphase.TokenFile to a file in a writable directory, or set Enphase.Token"

// LoginTokens supplies the gateway token of an Enlighten account. It is the
// only place that decides when a login happens: a stored token is used until
// the gateway rejects it or it nears its expiry, and logins are spaced by the
// login budget. Only a successful login replaces a token. Every failure wraps
// domain.ErrDeviceUnavailable: a login that fails now can work later, and a
// restart would only log in again.
type LoginTokens struct {
	login  cloudLogin
	store  stateStore
	logger *slog.Logger

	mu          sync.Mutex
	state       tokenState
	token       gatewayToken
	lastFailure error
}

// OpenLoginTokens reads the token file and writes it back, so that a file
// that cannot be saved stops the start. It does not contact Enphase.
func OpenLoginTokens(cfg LoginConfig, logger *slog.Logger) (*LoginTokens, error) {
	if cfg.TokenFile == "" {
		return nil, errors.New("no token file: " + tokenFileAdvice)
	}
	return openLoginTokens(newCloudLogin(cfg, logger), stateFile{path: cfg.TokenFile}, logger)
}

func openLoginTokens(login cloudLogin, store stateStore, logger *slog.Logger) (*LoginTokens, error) {
	tokens := &LoginTokens{login: login, store: store, logger: logger}
	stored, err := tokens.stored(time.Now())
	if err != nil {
		return nil, err
	}
	if err = tokens.use(stored); err != nil {
		return nil, err
	}
	if err = store.Save(stored); err != nil {
		return nil, fmt.Errorf("%w; %s", err, tokenFileAdvice)
	}
	return tokens, nil
}

// Token returns the stored token while it is good. When a new one is wanted
// but cannot be had, the old one is still returned as long as it has not
// expired: asking the gateway costs nothing.
func (s *LoginTokens) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	if !s.loginWanted(now) {
		return s.token.raw, nil
	}
	if err := s.logIn(ctx, now); err != nil && !s.token.usable(now) {
		return "", err
	}
	return s.token.raw, nil
}

// Rejected marks the token, unless a newer one has replaced it already. The
// token stays in use until a login brings a new one: the gateway may accept
// it again.
func (s *LoginTokens) Rejected(ctx context.Context, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if token == "" || token != s.token.raw || s.state.Rejected {
		return
	}
	s.logger.WarnContext(ctx, "the gateway rejected the enphase token; a new one is requested")
	s.state.Rejected = true
	s.save(ctx)
}

// Accepted clears the rejection. It leaves the login count alone while a
// refresh is due: the gateway then accepts the old token while the logins for
// a new one fail, and those must keep backing off.
func (s *LoginTokens) Accepted(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	accepted := s.state
	accepted.Rejected = false
	if !s.token.refreshDue(now) {
		accepted.Login = accepted.Login.proven(now)
	}
	if accepted == s.state {
		return
	}
	s.state = accepted
	s.save(ctx)
}

func (s *LoginTokens) loginWanted(now time.Time) bool {
	return s.state.Rejected || !s.token.usable(now) || s.token.refreshDue(now)
}

func (s *LoginTokens) logIn(ctx context.Context, now time.Time) error {
	if err := s.adoptStored(now); err != nil {
		return s.notAttempted(ctx, err)
	}
	if !s.loginWanted(now) {
		return nil
	}
	if !s.state.Login.allows(now) {
		return s.deferred()
	}
	// The attempt is on disk before the request leaves, so a crash or a
	// restart during the login cannot hide it.
	before := s.state.Login
	attempt := s.state
	attempt.Login = before.spend(now)
	if err := s.store.Save(attempt); err != nil {
		return s.notAttempted(ctx, err)
	}
	s.state = attempt

	token, err := s.requestToken(ctx, now)
	if err != nil {
		return s.loginFailed(ctx, err, before, now)
	}
	s.token, s.lastFailure = token, nil
	s.state.Token, s.state.Obtained, s.state.Rejected = token.raw, now, false
	s.save(ctx)
	s.logger.InfoContext(ctx, "enphase token obtained", slog.String("validUntil", token.validUntil()))
	return nil
}

// adoptStored takes over what another process, such as a probe, stored since
// the last save.
func (s *LoginTokens) adoptStored(now time.Time) error {
	stored, err := s.stored(now)
	if err != nil {
		return err
	}
	return s.use(s.state.merged(stored))
}

func (s *LoginTokens) stored(now time.Time) (tokenState, error) {
	stored, err := s.store.Load()
	if err != nil {
		return tokenState{}, err
	}
	return stored.forSerial(s.login.serial).sane(now), nil
}

func (s *LoginTokens) use(state tokenState) error {
	token, err := state.gatewayToken()
	if err != nil {
		return err
	}
	s.state, s.token = state, token
	return nil
}

func (s *LoginTokens) requestToken(ctx context.Context, now time.Time) (gatewayToken, error) {
	raw, err := s.login.token(ctx)
	if err != nil {
		return gatewayToken{}, err
	}
	token, err := parseGatewayToken(raw, now)
	if err != nil {
		return gatewayToken{}, fmt.Errorf("enphase %s: %w", stepToken, err)
	}
	if token.expired(now) {
		return gatewayToken{}, fmt.Errorf("enphase %s: token expired on %s", stepToken, token.validUntil())
	}
	return token, nil
}

// notAttempted reports a login that was not sent because the attempt could
// not be recorded. It is logged every time: a refresh that never happens
// would otherwise show only when the token expires.
func (s *LoginTokens) notAttempted(ctx context.Context, err error) error {
	s.logger.ErrorContext(ctx, "enphase login not attempted: the token file is unusable", slog.Any("error", err))
	return fmt.Errorf("%w: enphase login not attempted: %w", domain.ErrDeviceUnavailable, err)
}

func (s *LoginTokens) loginFailed(ctx context.Context, err error, before loginBudget, now time.Time) error {
	s.state.Login = afterFailedLogin(err, before, s.state.Login, now)
	s.lastFailure = err
	s.save(ctx)
	s.logger.WarnContext(ctx, "enphase login failed",
		slog.Any("error", err),
		slog.Int("attempts", s.state.Login.Failures),
		slog.Time("nextAttempt", s.state.Login.NextLoginAfter),
	)
	return s.deferred()
}

// afterFailedLogin gives the budget after a login failed: before is the
// budget without the attempt, spent the one with it.
func afterFailedLogin(err error, before, spent loginBudget, now time.Time) loginBudget {
	if neverConnected(err) {
		return before.notBefore(now.Add(unreachedWait))
	}
	if answer, ok := errors.AsType[*loginError](err); ok {
		return spent.notBefore(answer.retryAfter)
	}
	return spent
}

func (s *LoginTokens) deferred() error {
	next := s.state.Login.NextLoginAfter.UTC().Format(time.RFC3339)
	if s.lastFailure == nil {
		return fmt.Errorf("%w: next enphase login not before %s", domain.ErrDeviceUnavailable, next)
	}
	return fmt.Errorf("%w: %w; next enphase login not before %s", domain.ErrDeviceUnavailable, s.lastFailure, next)
}

// save logs a failure instead of returning it: the state in memory stays
// correct, and it is written again with the next change.
func (s *LoginTokens) save(ctx context.Context) {
	if err := s.store.Save(s.state); err != nil {
		s.logger.ErrorContext(ctx, "failed to save the enphase token file", slog.Any("error", err))
	}
}
