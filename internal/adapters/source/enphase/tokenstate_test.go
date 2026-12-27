package enphase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testState() tokenState {
	return tokenState{
		Serial: testSerial,
		Token:  "a.b.c",
		Login:  loginBudget{Failures: 3, NextLoginAfter: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)},
	}
}

func TestStateFile_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "enphase.json")
	file, err := openStateFile(path)
	if err != nil {
		t.Fatalf("openStateFile() error: %v", err)
	}

	if empty, loadErr := file.Load(); loadErr != nil || empty != (tokenState{}) {
		t.Fatalf("Load() without a file = %+v, %v, want an empty state", empty, loadErr)
	}
	for _, state := range []tokenState{{Serial: "first"}, testState()} {
		if err = file.Save(state); err != nil {
			t.Fatalf("Save() error: %v", err)
		}
	}

	got, err := file.Load()
	if err != nil || got != testState() {
		t.Errorf("Load() = %+v, %v, want %+v", got, err, testState())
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
	file, err := openStateFile(path)
	if err != nil {
		t.Fatalf("openStateFile() error: %v", err)
	}

	_, err = file.Load()
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "corrupt") {
		t.Errorf("Load() error = %v, want one that names the corrupt file", err)
	}
}

// The permission cases need a user that permissions apply to: root passes them.
func TestOpenStateFile_UnusablePath(t *testing.T) {
	dir := t.TempDir()
	readOnly := filepath.Join(dir, "readonly")
	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	tests := map[string]string{
		"missing directory":   filepath.Join(dir, "missing", "enphase.json"),
		"path is a directory": readOnly,
	}
	if os.Geteuid() != 0 {
		tests["read-only directory"] = filepath.Join(readOnly, "enphase.json")
	}
	for name, path := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := openStateFile(path)
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("openStateFile() error = %v, want one that names %s", err, path)
			}
		})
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

	err := stateFile{path: target}.Save(testState())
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
	if err := (stateFile{path: path}).Save(testState()); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("Save() error = %v, want one that names the file", err)
	}
}

func TestTokenState_ForSerial(t *testing.T) {
	state := testState()
	if got := state.forSerial(testSerial); got != state {
		t.Errorf("forSerial(same) = %+v, want it unchanged", got)
	}
	if got := state.forSerial("other"); got != (tokenState{Serial: "other"}) {
		t.Errorf("forSerial(other) = %+v, want an empty state for the other gateway", got)
	}
}
