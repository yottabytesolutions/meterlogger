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
}

func TestLoginBudget_SpendRecordsTheAttempt(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if got := (loginBudget{}).spend(now); !got.LastAttempt.Equal(now) {
		t.Errorf("spend() = %+v, want the attempt at %s", got, now)
	}
}

func TestLoginBudget_Proven(t *testing.T) {
	attempt := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	budget := loginBudget{Failures: 4, LastAttempt: attempt, NextLoginAfter: attempt.Add(8 * time.Minute)}
	for wait, wantFailures := range map[time.Duration]int{
		0: 4, time.Hour: 4, provenAfter - time.Second: 4, provenAfter: 0, 30 * provenAfter: 0,
	} {
		got := budget.proven(attempt.Add(wait))
		if got.Failures != wantFailures || !got.NextLoginAfter.Equal(budget.NextLoginAfter) {
			t.Errorf("proven() %s after the login = %+v, want %d failures and the same next login",
				wait, got, wantFailures)
		}
	}
}

func TestLoginBudget_Sane(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	tenYears := now.AddDate(10, 0, 0)
	usual := loginBudget{Failures: 3, LastAttempt: now.Add(-time.Hour), NextLoginAfter: now.Add(time.Hour)}
	tests := []struct {
		name   string
		budget loginBudget
		want   loginBudget
	}{
		{"unused", loginBudget{}, loginBudget{}},
		{"usual", usual, usual},
		{
			"longest wait the code produces",
			loginBudget{Failures: 1, NextLoginAfter: now.Add(maxLoginWait)},
			loginBudget{Failures: 1, NextLoginAfter: now.Add(maxLoginWait)},
		},
		{
			"clock was ten years ahead",
			loginBudget{Failures: 2, LastAttempt: tenYears, NextLoginAfter: tenYears},
			loginBudget{Failures: 2, LastAttempt: now, NextLoginAfter: now.Add(maxLoginWait)},
		},
		{"negative count", loginBudget{Failures: -7}, loginBudget{}},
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
	if maxLoginWait < maxLoginBackoff || maxLoginWait < unreachedWait {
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
