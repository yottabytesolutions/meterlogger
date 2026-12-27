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
	// file cannot be read or is locked.
	token       gatewayToken
	lastFailure error
}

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
	created, err := tokens.store.Check(ctx)
	if err != nil {
		return nil, err
	}
	if created {
		logger.WarnContext(ctx,
			"no stored Enphase token; if this appears at every start, the state directory is not persistent")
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
	err := s.update(ctx, now, func(state tokenState, checkpoint func(tokenState) error) (tokenState, error) {
		return s.withToken(ctx, now, state, checkpoint)
	})
	s.logUnusableFile(ctx, err)
	if s.token.usable(now) {
		return s.token.Raw, nil
	}
	return "", fmt.Errorf("%w: no enphase token: %w", domain.ErrDeviceUnavailable, err)
}

func (s *LoginTokens) Rejected(ctx context.Context, token string) {
	s.record(ctx, time.Now(), func(state tokenState) tokenState {
		marked := state.rejected(token)
		if !marked.equal(state) {
			s.logger.WarnContext(ctx, "the gateway rejected the enphase token; a new one is requested")
		}
		return marked
	})
}

func (s *LoginTokens) Accepted(ctx context.Context) {
	now := time.Now()
	s.record(ctx, now, func(state tokenState) tokenState { return state.accepted(now) })
}

func (s *LoginTokens) record(ctx context.Context, now time.Time, change func(tokenState) tokenState) {
	s.mu.Lock()
	defer s.mu.Unlock()

	err := s.update(ctx, now, func(state tokenState, _ func(tokenState) error) (tokenState, error) {
		return change(state), nil
	})
	if err != nil {
		s.logger.ErrorContext(ctx, "enphase token state not updated", slog.Any("error", err))
	}
}

// update runs change on the stored state. While the clock cannot be trusted
// the state is only read: a wait that is compared with a wrong clock, or
// repaired by one, would be lost.
func (s *LoginTokens) update(ctx context.Context, now time.Time, change stateChange) error {
	return s.store.Update(ctx, func(stored tokenState, checkpoint func(tokenState) error) (tokenState, error) {
		state := stored.forSerial(s.login.serial).sane(now)
		s.token = state.Token
		if !clockTrusted(now) {
			return stored, errClockWrong
		}
		state, err := change(state, checkpoint)
		s.token = state.Token
		return state, err
	})
}

func (s *LoginTokens) logUnusableFile(ctx context.Context, err error) {
	if errors.Is(err, errTokenFileLocked) {
		s.logger.WarnContext(ctx, "enphase token file is locked; no login is attempted", slog.Any("error", err))
	}
	if errors.Is(err, errTokenFile) {
		s.logger.ErrorContext(ctx, "enphase token file unusable; no login is attempted", slog.Any("error", err))
	}
}

func (s *LoginTokens) withToken(
	ctx context.Context, now time.Time, state tokenState, checkpoint func(tokenState) error,
) (tokenState, error) {
	if !state.loginWanted(now) {
		return state, nil
	}
	state = state.proven(now)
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
	s.lastFailure = nil
	state.Token, state.Obtained, state.Rejected = token, now, false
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
		slog.Int("attempts", budget.Attempts),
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
