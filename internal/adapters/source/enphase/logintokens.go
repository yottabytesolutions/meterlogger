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

var errClockWrong = errors.New("the system clock is before 2026; set the clock, no enphase login until then")

// LoginTokens supplies the gateway token of an Enlighten account. It is the
// only place that decides when a login happens: a stored token is used until
// the gateway rejects it or it nears its expiry, and logins are spaced by the
// login budget. Only a successful login replaces a token.
//
// The token file holds all state. Every call reads it, so nothing here can go
// stale. Every failure wraps domain.ErrDeviceUnavailable: a login that fails
// now can work later, and a restart would only log in again.
type LoginTokens struct {
	login  cloudLogin
	store  tokenStore
	logger *slog.Logger

	mu sync.Mutex
	// The token of the state that was read last. It is handed out when the
	// file cannot be read.
	token       gatewayToken
	lastFailure error
}

// decision gives the next state for a stored one that was checked against now.
type decision func(ctx context.Context, now time.Time, state tokenState, checkpoint func(tokenState) error) (
	tokenState, error,
)

// OpenLoginTokens reads the token file and writes it back, so that a file
// that cannot be saved stops the start. It does not contact Enphase.
func OpenLoginTokens(ctx context.Context, cfg LoginConfig, logger *slog.Logger) (*LoginTokens, error) {
	if cfg.TokenFile == "" {
		return nil, tokenFileError(errors.New("no token file is configured"))
	}
	return openLoginTokens(ctx, newCloudLogin(cfg, logger), stateFile{path: cfg.TokenFile}, logger)
}

func openLoginTokens(
	ctx context.Context, login cloudLogin, storage stateStorage, logger *slog.Logger,
) (*LoginTokens, error) {
	tokens := &LoginTokens{login: login, store: tokenStore{storage}, logger: logger}
	if err := tokens.store.Check(ctx); err != nil {
		return nil, err
	}
	return tokens, nil
}

// Token returns the stored token while it is good. When a new one is wanted
// but cannot be had, the old one is still returned as long as it has not
// expired: asking the gateway costs nothing.
func (s *LoginTokens) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now, err := s.update(ctx, s.withToken)
	if errors.Is(err, errTokenFile) {
		s.logger.ErrorContext(ctx, "enphase token file unusable; no login is attempted", slog.Any("error", err))
	}
	if s.token.usable(now) {
		return s.token.raw, nil
	}
	return "", fmt.Errorf("%w: no enphase token: %w", domain.ErrDeviceUnavailable, err)
}

// Rejected marks the token, unless a newer one has replaced it already. The
// token stays in use until a login brings a new one: the gateway may accept
// it again.
func (s *LoginTokens) Rejected(ctx context.Context, token string) {
	s.record(
		ctx,
		func(ctx context.Context, _ time.Time, state tokenState, _ func(tokenState) error) (tokenState, error) {
			if token == "" || token != state.Token || state.Rejected {
				return state, nil
			}
			s.logger.WarnContext(ctx, "the gateway rejected the enphase token; a new one is requested")
			state.Rejected = true
			return state, nil
		},
	)
}

// Accepted clears a rejection. For a token that was not rejected it is the
// proof that the last login was good.
func (s *LoginTokens) Accepted(ctx context.Context) {
	s.record(
		ctx,
		func(_ context.Context, now time.Time, state tokenState, _ func(tokenState) error) (tokenState, error) {
			if state.Rejected {
				state.Rejected = false
				return state, nil
			}
			return state.proven(now, s.token), nil
		},
	)
}

func (s *LoginTokens) record(ctx context.Context, decide decision) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.update(ctx, decide); err != nil {
		s.logger.ErrorContext(ctx, "enphase token state not updated", slog.Any("error", err))
	}
}

// update runs decide on the stored state. While the clock cannot be trusted
// the state is only read: a wait that is compared with a wrong clock, or
// repaired by one, would be lost.
func (s *LoginTokens) update(ctx context.Context, decide decision) (time.Time, error) {
	now := time.Now()
	return now, s.store.Update(ctx, func(stored tokenState, checkpoint func(tokenState) error) (tokenState, error) {
		state := stored.forSerial(s.login.serial).sane(now)
		token, err := state.gatewayToken()
		if err != nil {
			return stored, err
		}
		s.token = token
		if !clockTrusted(now) {
			return stored, errClockWrong
		}
		return decide(ctx, now, state, checkpoint)
	})
}

func loginWanted(state tokenState, token gatewayToken, now time.Time) bool {
	return state.Rejected || !token.usable(now) || token.refreshDue(now)
}

func (s *LoginTokens) withToken(
	ctx context.Context, now time.Time, state tokenState, checkpoint func(tokenState) error,
) (tokenState, error) {
	if !loginWanted(state, s.token, now) {
		return state, nil
	}
	state = state.proven(now, s.token)
	if !state.Login.allows(now) {
		return state, s.deferred(state.Login)
	}
	// The attempt is on record before the request leaves, so a crash or a
	// restart during the login cannot hide it.
	before := state.Login
	state.Login = before.spend(now)
	if err := checkpoint(state); err != nil {
		state.Login = before
		return state, err
	}

	token, err := s.requestToken(ctx, now)
	if err != nil {
		state.Login = afterFailedLogin(err, before, state.Login, now)
		return state, s.loginFailed(ctx, err, state.Login)
	}
	s.token, s.lastFailure = token, nil
	state.Token, state.Obtained, state.Rejected = token.raw, now, false
	s.logger.InfoContext(ctx, "enphase token obtained", slog.String("validUntil", token.validUntil()))
	return state, nil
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

// afterFailedLogin gives the budget after a login failed: before is the
// budget without the attempt, spent the one with it.
func afterFailedLogin(err error, before, spent loginBudget, now time.Time) loginBudget {
	if _, unsent := errors.AsType[*unsentLoginError](err); unsent {
		return before.unsent(now)
	}
	answer, answered := errors.AsType[*loginError](err)
	if !answered {
		return spent
	}
	if answer.blocked() {
		spent = spent.blocked()
	}
	return spent.notBefore(answer.retryAfter)
}

func (s *LoginTokens) loginFailed(ctx context.Context, err error, budget loginBudget) error {
	s.lastFailure = err
	s.logger.WarnContext(ctx, "enphase login failed",
		slog.Any("error", err),
		slog.Int("attempts", budget.Failures),
		slog.Time("nextAttempt", budget.NextLoginAfter),
	)
	return s.deferred(budget)
}

func (s *LoginTokens) deferred(budget loginBudget) error {
	next := budget.NextLoginAfter.UTC().Format(time.RFC3339)
	if s.lastFailure == nil {
		return fmt.Errorf("next enphase login not before %s", next)
	}
	return fmt.Errorf("%w; next enphase login not before %s", s.lastFailure, next)
}
