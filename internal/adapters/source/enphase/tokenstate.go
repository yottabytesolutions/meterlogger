package enphase

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// tokenState is what survives a restart: the token of one gateway, what the
// gateway last made of it, and how often a login was tried.
type tokenState struct {
	Serial   string      `json:"serial"`
	Token    string      `json:"token"`
	Obtained time.Time   `json:"obtained,omitzero"`
	Rejected bool        `json:"rejected"`
	Login    loginBudget `json:"login"`
}

// forSerial drops a state that belongs to another gateway.
func (s tokenState) forSerial(serial string) tokenState {
	if s.Serial != serial {
		return tokenState{Serial: serial}
	}
	return s
}

// sane repairs times that were stored while the clock was wrong.
func (s tokenState) sane(now time.Time) tokenState {
	if s.Obtained.After(now) {
		s.Obtained = now
	}
	s.Login = s.Login.sane(now)
	return s
}

// merged takes over what another process stored in the meantime: a newer
// token, or a login that is put off for longer.
func (s tokenState) merged(stored tokenState) tokenState {
	if stored.Token != "" && stored.Obtained.After(s.Obtained) {
		return stored
	}
	if stored.Login.NextLoginAfter.After(s.Login.NextLoginAfter) {
		s.Login = stored.Login
	}
	return s
}

func (s tokenState) gatewayToken() (gatewayToken, error) {
	if s.Token == "" {
		return gatewayToken{}, nil
	}
	return parseGatewayToken(s.Token, s.Obtained)
}

type stateStore interface {
	Load() (tokenState, error)
	Save(state tokenState) error
}

type stateFile struct {
	path string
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
	if len(data) == 0 {
		return state, nil
	}
	if err = json.Unmarshal(data, &state); err != nil {
		return tokenState{}, fmt.Errorf("token file %s is corrupt; repair or delete it: %w", f.path, err)
	}
	if _, err = state.gatewayToken(); err != nil {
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
	temp, err := os.CreateTemp(filepath.Dir(f.path), filepath.Base(f.path)+".*.tmp")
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
