package enphase

import (
	"net/http"
	"strconv"
	"time"
)

const (
	loginBackoffBase = time.Minute
	maxLoginBackoff  = 24 * time.Hour
	// An address or account that Enphase blocks stays blocked for a long
	// time, and every login can extend that.
	blockedBackoffBase = 6 * time.Hour
	// The longest a login is ever put off. A Retry-After or a stored time
	// beyond it is cut back, so one odd answer or a wrong clock cannot stop
	// logins for good.
	maxLoginWait = 30 * 24 * time.Hour
	// A login that was never sent says nothing about the account.
	unsentWait = 5 * time.Minute
	// A login counts as good when its token lasts a day, or up to its
	// refresh for a token that lives shorter, but never under three hours.
	provenAfter    = 24 * time.Hour
	minProvenAfter = 3 * time.Hour
	// 2026-01-01T00:00:00Z. A clock before it was never set: a host without
	// a battery starts in 1970.
	clockFloorUnix = 1767225600
)

// clockTrusted guards every decision that compares a stored time with now.
func clockTrusted(now time.Time) bool {
	return now.Unix() >= clockFloorUnix
}

// loginBudget limits how often the Enphase cloud is asked for a token. Enphase
// blocks an address that logs in too often, so every attempt is counted, also
// one that succeeds: a gateway can reject a fresh token.
type loginBudget struct {
	Attempts       int       `json:"attempts"`
	LastAttempt    time.Time `json:"lastAttempt,omitzero"`
	NextLoginAfter time.Time `json:"nextLoginAfter,omitzero"`
}

func (b loginBudget) equal(other loginBudget) bool {
	return b.Attempts == other.Attempts &&
		b.LastAttempt.Equal(other.LastAttempt) &&
		b.NextLoginAfter.Equal(other.NextLoginAfter)
}

func (b loginBudget) allows(now time.Time) bool {
	return !now.Before(b.NextLoginAfter)
}

func (b loginBudget) spend(now time.Time) loginBudget {
	attempts := b.Attempts + 1
	return loginBudget{Attempts: attempts, LastAttempt: now, NextLoginAfter: now.Add(loginBackoff(attempts))}
}

func (b loginBudget) notBefore(t time.Time) loginBudget {
	if t.After(b.NextLoginAfter) {
		b.NextLoginAfter = t
	}
	return b
}

// unsent takes back nothing: it is called on the budget from before the
// attempt, and only puts the next one off for a short time.
func (b loginBudget) unsent(now time.Time) loginBudget {
	return b.notBefore(now.Add(unsentWait))
}

// blocked puts the next login off by 6 hours, doubling up to 24.
func (b loginBudget) blocked() loginBudget {
	return b.notBefore(b.LastAttempt.Add(blockedBackoff(b.Attempts)))
}

// proven clears the count when the last login has shown to be good. It is
// good when it brought the current token (fromLastLogin), the gateway has not
// rejected that token, and the token has lasted long enough: a day, or until
// its refresh is due for a token that lives shorter. It keeps NextLoginAfter.
func (b loginBudget) proven(now time.Time, fromLastLogin, refreshDue bool) loginBudget {
	lasted := now.Sub(b.LastAttempt)
	if !fromLastLogin || lasted < minProvenAfter {
		return b
	}
	if lasted >= provenAfter || refreshDue {
		b.Attempts = 0
	}
	return b
}

// sane repairs a budget that was stored while the clock was wrong.
func (b loginBudget) sane(now time.Time) loginBudget {
	b.Attempts = max(b.Attempts, 0)
	if b.LastAttempt.After(now) {
		b.LastAttempt = now
	}
	if latest := now.Add(maxLoginWait); b.NextLoginAfter.After(latest) {
		b.NextLoginAfter = latest
	}
	return b
}

func loginBackoff(attempts int) time.Duration {
	return doubling(loginBackoffBase, attempts)
}

func blockedBackoff(attempts int) time.Duration {
	return doubling(blockedBackoffBase, attempts)
}

// doubling gives base for the first failure and twice the wait for every
// further one, up to maxLoginBackoff.
func doubling(base time.Duration, attempts int) time.Duration {
	backoff := base
	for range attempts - 1 {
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
