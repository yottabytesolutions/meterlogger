package enphase

import (
	"net/http"
	"testing"
	"time"
)

func TestLoginBackoff(t *testing.T) {
	tests := map[int]time.Duration{
		0:    time.Minute,
		1:    time.Minute,
		2:    2 * time.Minute,
		3:    4 * time.Minute,
		11:   1024 * time.Minute,
		12:   24 * time.Hour,
		13:   24 * time.Hour,
		5000: 24 * time.Hour,
	}
	for failures, want := range tests {
		if got := loginBackoff(failures); got != want {
			t.Errorf("loginBackoff(%d) = %s, want %s", failures, got, want)
		}
	}
}

func TestLoginBudget(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	var budget loginBudget
	if !budget.allows(now) {
		t.Fatal("an unused budget defers the first login")
	}

	for attempt, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
		budget = budget.spend(now)
		if budget.Failures != attempt+1 || !budget.NextLoginAfter.Equal(now.Add(wait)) {
			t.Fatalf("attempt %d: budget = %+v, want the next login %s later", attempt+1, budget, wait)
		}
		if budget.allows(now.Add(wait-time.Second)) || !budget.allows(now.Add(wait)) {
			t.Errorf("attempt %d: the next login is not allowed exactly after %s", attempt+1, wait)
		}
	}

	later := now.Add(time.Hour)
	if got := budget.notBefore(later); !got.NextLoginAfter.Equal(later) || got.Failures != budget.Failures {
		t.Errorf("notBefore(later) = %+v, want the later time and the same count", got)
	}
	if got := budget.notBefore(now); got != budget {
		t.Errorf("notBefore(earlier) = %+v, want %+v unchanged", got, budget)
	}
	if got := budget.notBefore(time.Time{}); got != budget {
		t.Errorf("notBefore(zero) = %+v, want %+v unchanged", got, budget)
	}

	proven := budget.proven()
	if proven.Failures != 0 || !proven.NextLoginAfter.Equal(budget.NextLoginAfter) {
		t.Errorf("proven() = %+v, want no failures and the same next login", proven)
	}
	if next := proven.spend(later); !next.NextLoginAfter.Equal(later.Add(time.Minute)) {
		t.Errorf("the backoff after an accepted token = %+v, want one minute", next)
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		header string
		want   time.Time
	}{
		{"absent", "", time.Time{}},
		{"unreadable", "soon", time.Time{}},
		{"seconds", "120", now.Add(2 * time.Minute)},
		{"negative seconds", "-5", now},
		{"date", now.Add(time.Hour).Format(http.TimeFormat), now.Add(time.Hour)},
		{"seconds beyond the limit", "99999999999999999", now.Add(maxRetryAfter)},
		{"date beyond the limit", now.AddDate(5, 0, 0).Format(http.TimeFormat), now.Add(maxRetryAfter)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := retryAfter(tt.header, now); !got.Equal(tt.want) {
				t.Errorf("retryAfter(%q) = %s, want %s", tt.header, got, tt.want)
			}
		})
	}
}
