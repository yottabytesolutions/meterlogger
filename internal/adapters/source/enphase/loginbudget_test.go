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
		if budget.Attempts != attempt+1 || !budget.NextLoginAfter.Equal(now.Add(wait)) {
			t.Fatalf("attempt %d: budget = %+v, want the next login %s later", attempt+1, budget, wait)
		}
		if budget.allows(now.Add(wait-time.Second)) || !budget.allows(now.Add(wait)) {
			t.Errorf("attempt %d: the next login is not allowed exactly after %s", attempt+1, wait)
		}
	}

	later := now.Add(time.Hour)
	if got := budget.notBefore(later); !got.NextLoginAfter.Equal(later) || got.Attempts != budget.Attempts {
		t.Errorf("notBefore(later) = %+v, want the later time and the same count", got)
	}
	if got := budget.notBefore(now); !got.equal(budget) {
		t.Errorf("notBefore(earlier) = %+v, want %+v unchanged", got, budget)
	}
	if got := budget.notBefore(time.Time{}); !got.equal(budget) {
		t.Errorf("notBefore(zero) = %+v, want %+v unchanged", got, budget)
	}
}

func TestLoginBudget_SpendRecordsTheAttempt(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if got := (loginBudget{}).spend(now); !got.LastAttempt.Equal(now) {
		t.Errorf("spend() = %+v, want the attempt at %s", got, now)
	}
}

func TestLoginBudget_Proven(t *testing.T) {
	attempt := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	budget := loginBudget{Attempts: 4, LastAttempt: attempt, NextLoginAfter: attempt.Add(8 * time.Minute)}
	tests := []struct {
		name          string
		lasted        time.Duration
		fromLastLogin bool
		refreshDue    bool
		wantFailures  int
	}{
		{"just logged in", 0, true, false, 4},
		{"an hour, refresh due", time.Hour, true, true, 4},
		{"just under three hours, refresh due", minProvenAfter - time.Second, true, true, 4},
		{"three hours, refresh due", minProvenAfter, true, true, 0},
		{"three hours, no refresh due", minProvenAfter, true, false, 4},
		{"just under a day, no refresh due", provenAfter - time.Second, true, false, 4},
		{"a day", provenAfter, true, false, 0},
		{"a month", 30 * provenAfter, true, false, 0},
		{"a day, token not from the last login", provenAfter, false, false, 4},
		{"a month, refresh due, token not from the last login", 30 * provenAfter, false, true, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := budget.proven(attempt.Add(tt.lasted), tt.fromLastLogin, tt.refreshDue)
			if got.Attempts != tt.wantFailures || !got.NextLoginAfter.Equal(budget.NextLoginAfter) ||
				!got.LastAttempt.Equal(budget.LastAttempt) {
				t.Errorf("proven() = %+v, want %d failures and the same times", got, tt.wantFailures)
			}
		})
	}
}

func TestLoginBudget_Blocked(t *testing.T) {
	attempt := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	for failures, want := range map[int]time.Duration{
		1: 6 * time.Hour, 2: 12 * time.Hour, 3: 24 * time.Hour, 4: 24 * time.Hour, 40: 24 * time.Hour,
	} {
		spent := loginBudget{Attempts: failures, LastAttempt: attempt, NextLoginAfter: attempt.Add(time.Minute)}
		if got := spent.blocked(); !got.NextLoginAfter.Equal(attempt.Add(want)) || got.Attempts != failures {
			t.Errorf("blocked() after %d failures = %+v, want the next login %s later", failures, got, want)
		}
	}
}

func TestLoginBudget_Unsent(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	before := loginBudget{Attempts: 3, LastAttempt: now.Add(-time.Hour), NextLoginAfter: now.Add(-time.Minute)}
	want := before
	want.NextLoginAfter = now.Add(unsentWait)
	if got := before.unsent(now); !got.equal(want) {
		t.Errorf("unsent() = %+v, want %+v", got, want)
	}
}

func TestLoginBudget_Sane(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	tenYears := now.AddDate(10, 0, 0)
	usual := loginBudget{Attempts: 3, LastAttempt: now.Add(-time.Hour), NextLoginAfter: now.Add(time.Hour)}
	tests := []struct {
		name   string
		budget loginBudget
		want   loginBudget
	}{
		{"unused", loginBudget{}, loginBudget{}},
		{"usual", usual, usual},
		{
			"longest wait the code produces",
			loginBudget{Attempts: 1, NextLoginAfter: now.Add(maxLoginWait)},
			loginBudget{Attempts: 1, NextLoginAfter: now.Add(maxLoginWait)},
		},
		{
			"clock was ten years ahead",
			loginBudget{Attempts: 2, LastAttempt: tenYears, NextLoginAfter: tenYears},
			loginBudget{Attempts: 2, LastAttempt: now, NextLoginAfter: now.Add(maxLoginWait)},
		},
		{"negative count", loginBudget{Attempts: -7}, loginBudget{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.budget.sane(now); got != tt.want {
				t.Errorf("sane() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestMaxLoginWaitCoversEveryWait(t *testing.T) {
	if maxLoginWait < maxLoginBackoff || maxLoginWait < unsentWait {
		t.Errorf("maxLoginWait = %s is shorter than a wait the code produces", maxLoginWait)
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
		{"seconds beyond the limit", "99999999999999999", now.Add(maxLoginWait)},
		{"date beyond the limit", now.AddDate(5, 0, 0).Format(http.TimeFormat), now.Add(maxLoginWait)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := retryAfter(tt.header, now); !got.Equal(tt.want) {
				t.Errorf("retryAfter(%q) = %s, want %s", tt.header, got, tt.want)
			}
		})
	}
}
