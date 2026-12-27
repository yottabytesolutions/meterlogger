package enphase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testState(t *testing.T) tokenState {
	t.Helper()
	at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	return tokenState{
		Serial:   testSerial,
		Token:    heldToken(t, signedToken(t, at, at.AddDate(1, 0, 0))),
		Obtained: at,
		Rejected: true,
		Login:    loginBudget{Attempts: 3, LastAttempt: at, NextLoginAfter: at.Add(4 * time.Minute)},
	}
}

func TestStateFile_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "enphase.json")
	file := stateFile{path: path}

	if empty, err := file.Load(); !errors.Is(err, errNoTokenFile) || !empty.equal(tokenState{}) {
		t.Fatalf("Load() without a file = %+v, %v, want no state and errNoTokenFile", empty, err)
	}
	for _, state := range []tokenState{{Serial: "first"}, testState(t)} {
		if err := file.Save(state); err != nil {
			t.Fatalf("Save() error: %v", err)
		}
	}

	got, err := file.Load()
	if err != nil || !got.equal(testState(t)) {
		t.Errorf("Load() = %+v, %v, want %+v", got, err, testState(t))
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v, %v, want 0600", info.Mode().Perm(), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("directory holds %d entries, %v, want only the token file", len(entries), err)
	}
}

func TestStateFile_Corrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enphase.json")
	if err := os.WriteFile(path, []byte(`{"serial":`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := stateFile{path: path}.Load()
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "corrupt") {
		t.Errorf("Load() error = %v, want one that names the corrupt file", err)
	}
}

func TestStateFile_SaveFailureLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "enphase.json")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	err := stateFile{path: target}.Save(testState(t))
	if err == nil || !strings.Contains(err.Error(), target) {
		t.Errorf("Save() onto a directory: error = %v, want one that names the file", err)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil || len(entries) != 1 {
		t.Errorf("directory holds %d entries, %v, want no temp file left", len(entries), readErr)
	}
}

func TestStateFile_SaveInMissingDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "enphase.json")
	if err := (stateFile{path: path}).Save(testState(t)); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("Save() error = %v, want one that names the file", err)
	}
}

func TestTokenState_ForSerial(t *testing.T) {
	state := testState(t)
	if got := state.forSerial(testSerial); !got.equal(state) {
		t.Errorf("forSerial(same) = %+v, want it unchanged", got)
	}
	if got := state.forSerial("other"); !got.equal(tokenState{Serial: "other"}) {
		t.Errorf("forSerial(other) = %+v, want an empty state for the other gateway", got)
	}
}

func TestTokenState_Sane(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	tenYears := now.AddDate(10, 0, 0)
	wrong := tokenState{Obtained: tenYears, Login: loginBudget{Attempts: -1, NextLoginAfter: tenYears}}

	got := wrong.sane(now)

	want := tokenState{Obtained: now, Login: loginBudget{NextLoginAfter: now.Add(maxLoginWait)}}
	if !got.equal(want) {
		t.Errorf("sane() = %+v, want %+v", got, want)
	}
	if usual := testState(t); usual.sane(usual.Obtained.Add(time.Hour)) != usual {
		t.Error("sane() changed a state from a right clock")
	}
}

func TestTokenState_Proven(t *testing.T) {
	login := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	token := gatewayToken{Raw: "t", IssuedAt: login, ExpiresAt: login.Add(12 * time.Hour)}
	good := tokenState{
		Serial: testSerial, Token: token, Obtained: login,
		Login: loginBudget{Attempts: 3, LastAttempt: login, NextLoginAfter: login.Add(4 * time.Minute)},
	}
	rejected, failedSince, empty := good, good, good
	rejected.Rejected = true
	failedSince.Login.LastAttempt = login.Add(time.Minute)
	empty.Token = gatewayToken{}
	tests := []struct {
		name         string
		state        tokenState
		after        time.Duration
		wantFailures int
	}{
		{"before the refresh window", good, 9*time.Hour - time.Second, 3},
		{"in the refresh window", good, 9 * time.Hour, 0},
		{"after a day", good, 24 * time.Hour, 0},
		{"rejected by the gateway", rejected, 24 * time.Hour, 3},
		{"a later login failed", failedSince, 24 * time.Hour, 3},
		{"no token", empty, 24 * time.Hour, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.state.proven(login.Add(tt.after))
			want := tt.state
			want.Login.Attempts = tt.wantFailures
			if !got.equal(want) {
				t.Errorf("proven() = %+v, want %+v", got, want)
			}
		})
	}
}

const (
	changedToken = "new"
	spentToken   = "spent"
)

func TestTokenStore_UpdateSavesOnlyWhatChanged(t *testing.T) {
	failed := errors.New("decided against it")
	tests := []struct {
		name      string
		change    stateChange
		wantSaves int
		wantToken string
		wantErr   error
	}{
		{
			"unchanged",
			func(stored tokenState, _ func(tokenState) error) (tokenState, error) { return stored, nil },
			0, "", nil,
		},
		{
			"changed",
			func(stored tokenState, _ func(tokenState) error) (tokenState, error) {
				stored.Token.Raw = changedToken
				return stored, nil
			},
			1, changedToken, nil,
		},
		{
			"changed with an error",
			func(stored tokenState, _ func(tokenState) error) (tokenState, error) {
				stored.Token.Raw = changedToken
				return stored, failed
			},
			1, changedToken, failed,
		},
		{
			"checkpoint, then unchanged",
			func(stored tokenState, checkpoint func(tokenState) error) (tokenState, error) {
				stored.Token.Raw = spentToken
				return stored, checkpoint(stored)
			},
			1, spentToken, nil,
		},
		{
			"checkpoint, then changed",
			func(stored tokenState, checkpoint func(tokenState) error) (tokenState, error) {
				stored.Token.Raw = spentToken
				err := checkpoint(stored)
				stored.Token.Raw = changedToken
				return stored, err
			},
			2, changedToken, nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			storage := &memoryState{}

			err := tokenStore{storage}.Update(t.Context(), tt.change)

			if !errors.Is(err, tt.wantErr) || (tt.wantErr == nil && err != nil) {
				t.Errorf("Update() error = %v, want %v", err, tt.wantErr)
			}
			if storage.saveCount() != tt.wantSaves || storage.stored().Token.Raw != tt.wantToken {
				t.Errorf("saves = %d, stored token = %q, want %d and %q",
					storage.saveCount(), storage.stored().Token.Raw, tt.wantSaves, tt.wantToken)
			}
		})
	}
}

func TestTokenStore_FailuresAreTokenFileErrors(t *testing.T) {
	broken := errors.New("input/output error")
	change := func(stored tokenState, checkpoint func(tokenState) error) (tokenState, error) {
		stored.Token.Raw = changedToken
		return stored, checkpoint(stored)
	}
	tests := map[string]stateStorage{
		"load": &memoryState{loadErr: broken},
		"save": &memoryState{failFrom: 1, saveErr: broken},
		"lock": lockFails{memoryState: &memoryState{}, err: broken},
	}
	for name, storage := range tests {
		t.Run(name, func(t *testing.T) {
			store := tokenStore{storage}
			_, checkErr := store.Check(t.Context())
			for call, err := range map[string]error{"Update": store.Update(t.Context(), change), "Check": checkErr} {
				if !errors.Is(err, errTokenFile) || !errors.Is(err, broken) ||
					!strings.Contains(err.Error(), tokenFileAdvice) {
					t.Errorf("%s() error = %v, want a token file error with the cause and the advice", call, err)
				}
			}
		})
	}
}

func TestTokenStore_CheckReportsAMissingFile(t *testing.T) {
	store := tokenStore{stateFile{path: filepath.Join(t.TempDir(), "enphase.json")}}
	for start, want := range []bool{true, false} {
		if created, err := store.Check(t.Context()); err != nil || created != want {
			t.Errorf("Check() %d = %t, %v, want %t", start+1, created, err, want)
		}
	}
}

func TestTokenState_RejectedAndAccepted(t *testing.T) {
	at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	held := tokenState{
		Token: gatewayToken{Raw: "current"}, Obtained: at,
		Login: loginBudget{Attempts: 2, LastAttempt: at},
	}
	marked := held
	marked.Rejected = true
	proven := held
	proven.Login.Attempts = 0
	tests := []struct {
		name string
		got  tokenState
		want tokenState
	}{
		{"rejection of the current token", held.rejected("current"), marked},
		{"rejection of another token", held.rejected("older"), held},
		{"rejection without a token", tokenState{}.rejected(""), tokenState{}},
		{"acceptance clears the mark and proves nothing", marked.accepted(at.Add(provenAfter)), held},
		{"acceptance after a day proves the login", held.accepted(at.Add(provenAfter)), proven},
		{"acceptance after an hour proves nothing", held.accepted(at.Add(time.Hour)), held},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s: state = %+v, want %+v", tt.name, tt.got, tt.want)
		}
	}
}

type lockFails struct {
	*memoryState

	err error
}

func (l lockFails) Lock(context.Context) (func() error, error) { return nil, l.err }

func TestStateFile_LockExcludesAndHonoursTheContext(t *testing.T) {
	file := stateFile{path: filepath.Join(t.TempDir(), "enphase.json")}
	unlock, err := file.Lock(t.Context())
	if err != nil {
		t.Fatalf("Lock() error: %v", err)
	}

	waiting, cancel := context.WithTimeout(t.Context(), 4*lockPollInterval)
	defer cancel()
	if _, err = file.Lock(waiting); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Lock() of a locked file = %v, want it to give up with the context", err)
	}

	released := make(chan error, 1)
	go func() {
		second, lockErr := file.Lock(t.Context())
		if lockErr == nil {
			lockErr = second()
		}
		released <- lockErr
	}()
	time.Sleep(2 * lockPollInterval)
	if err = unlock(); err != nil {
		t.Fatalf("unlock error: %v", err)
	}
	if err = <-released; err != nil {
		t.Errorf("Lock() after the release = %v, want the lock", err)
	}
}

func TestStateFile_LockInMissingDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "enphase.json")
	if _, err := (stateFile{path: path}).Lock(t.Context()); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("Lock() error = %v, want one that names the file", err)
	}
}

func TestStateFile_EmptyFileIsAnEmptyState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enphase.json")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if state, err := (stateFile{path: path}).Load(); err != nil || !state.equal(tokenState{}) {
		t.Errorf("Load() = %+v, %v, want an empty state", state, err)
	}
}
