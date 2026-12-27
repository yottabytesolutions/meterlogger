package enphase

import (
	"net/http"
	"strconv"
	"time"
)

const (
	loginBackoffBase = time.Minute
	maxLoginBackoff  = 24 * time.Hour
	// A Retry-After beyond this is treated as this, so one odd answer cannot
	// stop logins for good.
	maxRetryAfter = 30 * 24 * time.Hour
)

// loginBudget limits how often the Enphase cloud is asked for a token. Enphase
// blocks an address that logs in too often, so every attempt is counted, also
// one that succeeds: the count is cleared when the gateway accepts the token.
type loginBudget struct {
	Failures       int       `json:"failures"`
	NextLoginAfter time.Time `json:"nextLoginAfter"`
}

func (b loginBudget) allows(now time.Time) bool {
	return !now.Before(b.NextLoginAfter)
}

func (b loginBudget) spend(now time.Time) loginBudget {
	failures := b.Failures + 1
	return loginBudget{Failures: failures, NextLoginAfter: now.Add(loginBackoff(failures))}
}

func (b loginBudget) notBefore(t time.Time) loginBudget {
	if t.After(b.NextLoginAfter) {
		b.NextLoginAfter = t
	}
	return b
}

// proven keeps NextLoginAfter, so two logins are never closer than the base backoff.
func (b loginBudget) proven() loginBudget {
	b.Failures = 0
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
	latest := now.Add(maxRetryAfter)
	if seconds, err := strconv.ParseInt(header, 10, 64); err == nil {
		bounded := min(max(seconds, 0), int64(maxRetryAfter/time.Second))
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
