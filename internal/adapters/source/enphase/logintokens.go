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

// LoginTokens supplies the gateway token of an Enlighten account. It is the
// only place that decides when a login happens: a stored token is used until
// the gateway rejects it or it nears its expiry, and logins are spaced by the
// login budget. Every failure wraps domain.ErrDeviceUnavailable: a login that
// fails now can work later, and a restart would only log in again.
type LoginTokens struct {
	login  cloudLogin
	store  stateSaver
	logger *slog.Logger

	mu          sync.Mutex
	state       tokenState
	token       gatewayToken
	lastFailure error
}

// OpenLoginTokens reads the token file, if one is configured. It does not
// contact Enphase.
func OpenLoginTokens(cfg LoginConfig, logger *slog.Logger) (*LoginTokens, error) {
	return openLoginTokens(newCloudLogin(cfg, logger), cfg.TokenFile, logger)
}

func openLoginTokens(login cloudLogin, tokenFile string, logger *slog.Logger) (*LoginTokens, error) {
	if tokenFile == "" {
		logger.Warn("Enphase.TokenFile is not set; the token is requested again after every restart")
		return newLoginTokens(login, unsavedState{}, tokenState{}, logger)
	}
	file, err := openStateFile(tokenFile)
	if err != nil {
		return nil, err
	}
	state, err := file.Load()
	if err != nil {
		return nil, err
	}
	tokens, err := newLoginTokens(login, file, state, logger)
	if err != nil {
		return nil, fmt.Errorf("token file %s is corrupt; repair or delete it: %w", tokenFile, err)
	}
	return tokens, nil
}

func newLoginTokens(
	login cloudLogin, store stateSaver, state tokenState, logger *slog.Logger,
) (*LoginTokens, error) {
	tokens := &LoginTokens{login: login, store: store, logger: logger, state: state.forSerial(login.serial)}
	if tokens.state.Token == "" {
		return tokens, nil
	}
	token, err := parseGatewayToken(tokens.state.Token)
	if err != nil {
		return nil, err
	}
	tokens.token = token
	return tokens, nil
}

// Token returns the stored token while it is good. A refresh that cannot
// happen or fails does not take a token away that is still valid.
func (s *LoginTokens) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	usable := s.token.usable(now)
	if usable && !s.token.refreshDue(now) {
		return s.token.raw, nil
	}
	if err := s.logIn(ctx, now); err != nil && !usable {
		return "", err
	}
	return s.token.raw, nil
}

// Rejected drops the token, unless a newer one has replaced it already.
func (s *LoginTokens) Rejected(ctx context.Context, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if token == "" || token != s.token.raw {
		return
	}
	s.logger.WarnContext(ctx, "the gateway rejected the enphase token; a new one is requested")
	s.token = gatewayToken{}
	s.state.Token = ""
	s.save(ctx)
}

// Accepted clears the login count. It leaves the count alone while a refresh
// is due: the gateway then accepts the old token while the logins for a new
// one fail, and those must keep backing off.
func (s *LoginTokens) Accepted(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.state.Login.Failures == 0 || s.token.refreshDue(time.Now()) {
		return
	}
	s.state.Login = s.state.Login.proven()
	s.save(ctx)
}

func (s *LoginTokens) logIn(ctx context.Context, now time.Time) error {
	if !s.state.Login.allows(now) {
		return s.deferred()
	}
	// The attempt is on disk before the request leaves, so a crash or a
	// restart during the login cannot hide it.
	attempt := s.state
	attempt.Login = attempt.Login.spend(now)
	if err := s.store.Save(attempt); err != nil {
		return fmt.Errorf("%w: enphase login not attempted: %w", domain.ErrDeviceUnavailable, err)
	}
	s.state = attempt

	token, err := s.requestToken(ctx, now)
	if err != nil {
		return s.loginFailed(ctx, err)
	}
	s.token, s.state.Token, s.lastFailure = token, token.raw, nil
	s.save(ctx)
	s.logger.InfoContext(ctx, "enphase token obtained", slog.String("validUntil", token.validUntil()))
	return nil
}

func (s *LoginTokens) requestToken(ctx context.Context, now time.Time) (gatewayToken, error) {
	raw, err := s.login.token(ctx)
	if err != nil {
		return gatewayToken{}, err
	}
	token, err := parseGatewayToken(raw)
	if err != nil {
		return gatewayToken{}, fmt.Errorf("enphase %s: %w", stepToken, err)
	}
	if token.expired(now) {
		return gatewayToken{}, fmt.Errorf("enphase %s: token expired on %s", stepToken, token.validUntil())
	}
	return token, nil
}

func (s *LoginTokens) loginFailed(ctx context.Context, err error) error {
	if answer, ok := errors.AsType[*loginError](err); ok {
		s.state.Login = s.state.Login.notBefore(answer.retryAfter)
	}
	s.lastFailure = err
	s.save(ctx)
	s.logger.WarnContext(ctx, "enphase login failed",
		slog.Any("error", err),
		slog.Int("attempts", s.state.Login.Failures),
		slog.Time("nextAttempt", s.state.Login.NextLoginAfter),
	)
	return s.deferred()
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
