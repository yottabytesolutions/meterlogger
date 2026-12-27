package enphase

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// tokenState is what survives a restart: the token of one gateway and how
// often a login was tried for it.
type tokenState struct {
	Serial string      `json:"serial"`
	Token  string      `json:"token"`
	Login  loginBudget `json:"login"`
}

// forSerial drops a state that belongs to another gateway.
func (s tokenState) forSerial(serial string) tokenState {
	if s.Serial != serial {
		return tokenState{Serial: serial}
	}
	return s
}

type stateSaver interface {
	Save(state tokenState) error
}

// unsavedState keeps nothing: the state then lives as long as the process.
type unsavedState struct{}

func (unsavedState) Save(tokenState) error { return nil }

type stateFile struct {
	path string
}

// openStateFile fails when the file could not be written later, so that a
// wrong path shows at startup and not at the first login.
func openStateFile(path string) (stateFile, error) {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return stateFile{}, fmt.Errorf("token file %s is a directory", path)
	}
	probe, err := os.CreateTemp(filepath.Dir(path), tempPattern(path))
	if err != nil {
		return stateFile{}, fmt.Errorf("token file %s cannot be written: %w", path, err)
	}
	if err = errors.Join(probe.Close(), os.Remove(probe.Name())); err != nil {
		return stateFile{}, fmt.Errorf("token file %s cannot be written: %w", path, err)
	}
	return stateFile{path: path}, nil
}

func (f stateFile) Load() (tokenState, error) {
	data, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return tokenState{}, nil
	}
	if err != nil {
		return tokenState{}, fmt.Errorf("read token file %s: %w", f.path, err)
	}
	var state tokenState
	if err = json.Unmarshal(data, &state); err != nil {
		return tokenState{}, fmt.Errorf("token file %s is corrupt; repair or delete it: %w", f.path, err)
	}
	return state, nil
}

// Save replaces the file in one step, so a crash leaves the old or the new
// state and never half of one. A temp file is created with mode 0600.
func (f stateFile) Save(state tokenState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode token file %s: %w", f.path, err)
	}
	temp, err := os.CreateTemp(filepath.Dir(f.path), tempPattern(f.path))
	if err != nil {
		return fmt.Errorf("write token file %s: %w", f.path, err)
	}
	if err = errors.Join(writeSynced(temp, data), temp.Close()); err == nil {
		err = os.Rename(temp.Name(), f.path)
	}
	if err != nil {
		return fmt.Errorf("write token file %s: %w", f.path, errors.Join(err, os.Remove(temp.Name())))
	}
	return nil
}

func writeSynced(file *os.File, data []byte) error {
	if _, err := file.Write(data); err != nil {
		return err
	}
	return file.Sync()
}

func tempPattern(path string) string {
	return filepath.Base(path) + ".*.tmp"
}
