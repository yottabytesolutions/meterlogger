package enphase

import (
	"net/http"
	"strconv"
	"time"
)

const (
	loginBackoffBase = time.Minute
	maxLoginBackoff  = 24 * time.Hour
	// The longest a login is ever put off. A Retry-After or a stored time
	// beyond it is cut back, so one odd answer or a wrong clock cannot stop
	// logins for good.
	maxLoginWait = 30 * 24 * time.Hour
	// A login that never reached Enphase says nothing about the account.
	unreachedWait = 5 * time.Minute
	// A token counts as good when the gateway still accepts it this long
	// after the last login.
	provenAfter = 24 * time.Hour
)

// loginBudget limits how often the Enphase cloud is asked for a token. Enphase
// blocks an address that logs in too often, so every attempt is counted, also
// one that succeeds: a gateway can reject a fresh token.
type loginBudget struct {
	Failures       int       `json:"failures"`
	LastAttempt    time.Time `json:"lastAttempt,omitzero"`
	NextLoginAfter time.Time `json:"nextLoginAfter,omitzero"`
}

func (b loginBudget) allows(now time.Time) bool {
	return !now.Before(b.NextLoginAfter)
}

func (b loginBudget) spend(now time.Time) loginBudget {
	failures := b.Failures + 1
	return loginBudget{Failures: failures, LastAttempt: now, NextLoginAfter: now.Add(loginBackoff(failures))}
}

func (b loginBudget) notBefore(t time.Time) loginBudget {
	if t.After(b.NextLoginAfter) {
		b.NextLoginAfter = t
	}
	return b
}

// proven clears the count once the gateway has accepted tokens for a day
// without a new login. It keeps NextLoginAfter.
func (b loginBudget) proven(now time.Time) loginBudget {
	if now.Sub(b.LastAttempt) >= provenAfter {
		b.Failures = 0
	}
	return b
}

// sane repairs a budget that was stored while the clock was wrong.
func (b loginBudget) sane(now time.Time) loginBudget {
	b.Failures = max(b.Failures, 0)
	if b.LastAttempt.After(now) {
		b.LastAttempt = now
	}
	if latest := now.Add(maxLoginWait); b.NextLoginAfter.After(latest) {
		b.NextLoginAfter = latest
	}
	return b
}

func loginBackoff(failures int) time.Duration {
	backoff := loginBackoffBase
	for range failures - 1 {
		if backoff >= maxLoginBackoff {
			break
		}
		backoff *= 2
	}
	return min(backoff, maxLoginBackoff)
}

// retryAfter reads a Retry-After header: seconds or an HTTP date. It returns
// the zero time for a missing or unreadable header.
func retryAfter(header string, now time.Time) time.Time {
	latest := now.Add(maxLoginWait)
	if seconds, err := strconv.ParseInt(header, 10, 64); err == nil {
		bounded := min(max(seconds, 0), int64(maxLoginWait/time.Second))
		return now.Add(time.Duration(bounded) * time.Second)
	}
	date, err := http.ParseTime(header)
	if err != nil {
		return time.Time{}
	}
	if date.After(latest) {
		return latest
	}
	return date
}
