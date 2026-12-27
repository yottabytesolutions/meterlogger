package enphase

import (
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
		Token:    signedToken(t, at, at.AddDate(1, 0, 0)),
		Obtained: at,
		Rejected: true,
		Login:    loginBudget{Failures: 3, LastAttempt: at, NextLoginAfter: at.Add(4 * time.Minute)},
	}
}

func TestStateFile_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "enphase.json")
	file := stateFile{path: path}

	if empty, err := file.Load(); err != nil || empty != (tokenState{}) {
		t.Fatalf("Load() without a file = %+v, %v, want an empty state", empty, err)
	}
	for _, state := range []tokenState{{Serial: "first"}, testState(t)} {
		if err := file.Save(state); err != nil {
			t.Fatalf("Save() error: %v", err)
		}
	}

	got, err := file.Load()
	if err != nil || got != testState(t) {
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
	if got := state.forSerial(testSerial); got != state {
		t.Errorf("forSerial(same) = %+v, want it unchanged", got)
	}
	if got := state.forSerial("other"); got != (tokenState{Serial: "other"}) {
		t.Errorf("forSerial(other) = %+v, want an empty state for the other gateway", got)
	}
}

func TestTokenState_Sane(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	tenYears := now.AddDate(10, 0, 0)
	wrong := tokenState{Obtained: tenYears, Login: loginBudget{Failures: -1, NextLoginAfter: tenYears}}

	got := wrong.sane(now)

	want := tokenState{Obtained: now, Login: loginBudget{NextLoginAfter: now.Add(maxLoginWait)}}
	if got != want {
		t.Errorf("sane() = %+v, want %+v", got, want)
	}
	if usual := testState(t); usual.sane(usual.Obtained.Add(time.Hour)) != usual {
		t.Error("sane() changed a state from a right clock")
	}
}

func TestTokenState_Merged(t *testing.T) {
	at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ours := tokenState{
		Serial: testSerial, Token: "ours", Obtained: at, Rejected: true,
		Login: loginBudget{Failures: 2, NextLoginAfter: at.Add(time.Minute)},
	}
	newerToken := tokenState{Serial: testSerial, Token: "theirs", Obtained: at.Add(time.Second)}
	laterLogin := tokenState{Serial: testSerial, Login: loginBudget{Failures: 5, NextLoginAfter: at.Add(time.Hour)}}
	oursWithLaterLogin := ours
	oursWithLaterLogin.Login = laterLogin.Login
	tests := []struct {
		name   string
		stored tokenState
		want   tokenState
	}{
		{"same state", ours, ours},
		{"empty file", tokenState{Serial: testSerial}, ours},
		{"older token", tokenState{Serial: testSerial, Token: "old", Obtained: at.Add(-time.Hour)}, ours},
		{"newer token", newerToken, newerToken},
		{"login put off for longer", laterLogin, oursWithLaterLogin},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ours.merged(tt.stored); got != tt.want {
				t.Errorf("merged() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestStateFile_EmptyFileIsAnEmptyState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enphase.json")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if state, err := (stateFile{path: path}).Load(); err != nil || state != (tokenState{}) {
		t.Errorf("Load() = %+v, %v, want an empty state", state, err)
	}
}

func TestStateFile_UnreadableToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enphase.json")
	if err := os.WriteFile(path, []byte(`{"token":"s3cret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := stateFile{path: path}.Load()
	if err == nil || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("Load() error = %v, want one that names the file and not the token", err)
	}
}
