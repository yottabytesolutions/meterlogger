package enphase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// tokenState is what survives a restart: the token of one gateway, what the
// gateway last made of it, and how often a login was tried.
type tokenState struct {
	Serial   string       `json:"serial"`
	Token    gatewayToken `json:"token"`
	Obtained time.Time    `json:"obtained,omitzero"`
	Rejected bool         `json:"rejected"`
	Login    loginBudget  `json:"login"`
}

func (s tokenState) equal(other tokenState) bool {
	return s.Serial == other.Serial &&
		s.Rejected == other.Rejected &&
		s.Obtained.Equal(other.Obtained) &&
		s.Token.equal(other.Token) &&
		s.Login.equal(other.Login)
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

func (s tokenState) loginWanted(now time.Time) bool {
	return s.Rejected || !s.Token.usable(now) || s.Token.refreshDue(now)
}

// proven clears the login count when the last login has shown to be good.
func (s tokenState) proven(now time.Time) tokenState {
	fromLastLogin := s.Token.Raw != "" && !s.Rejected && s.Obtained.Equal(s.Login.LastAttempt)
	s.Login = s.Login.proven(now, fromLastLogin, s.Token.refreshDue(now))
	return s
}

// rejected marks the token, unless a newer one has replaced it already. The
// token stays in use until a login brings a new one: the gateway may accept
// it again.
func (s tokenState) rejected(token string) tokenState {
	if token != "" && token == s.Token.Raw {
		s.Rejected = true
	}
	return s
}

// accepted clears a rejection. For a token that was not rejected it is the
// proof that the last login was good.
func (s tokenState) accepted(now time.Time) tokenState {
	if s.Rejected {
		s.Rejected = false
		return s
	}
	return s.proven(now)
}

// errTokenFile marks every failure to read or write the stored state.
var errTokenFile = errors.New("token file unusable")

// errTokenFileLocked is no fault of the file or its directory: another
// process has held the lock for longer than a login can take.
var errTokenFileLocked = errors.New("another process holds the token file lock")

// errNoTokenFile is how a storage says that nothing was stored yet.
var errNoTokenFile = errors.New("no token file yet")

const tokenFileAdvice = "set Enphase.TokenFile to a file in a directory that the user MeterLogger runs as " +
	"can write (100:102 in the Docker image), or set Enphase.Token"

func tokenFileError(err error) error {
	if err == nil || errors.Is(err, errTokenFileLocked) {
		return err
	}
	return fmt.Errorf("%w: %w; %s", errTokenFile, err, tokenFileAdvice)
}

// stateChange decides on the next state, given the stored one. With
// checkpoint it stores a state before it goes on, for a step that must be on
// record even if the process dies during it.
type stateChange func(stored tokenState, checkpoint func(tokenState) error) (tokenState, error)

type stateStorage interface {
	Lock(ctx context.Context) (unlock func() error, err error)
	Load() (tokenState, error)
	Save(state tokenState) error
}

// tokenStore makes the stored state the single source of truth: every change
// reads it under an exclusive lock and writes back what changed. Processes
// that share the file, such as a probe next to the service, therefore see
// each other's token and waits, and never log in at the same moment.
type tokenStore struct {
	storage stateStorage
}

// Update stores what change returns, also when change returns an error. The
// error of change is returned as it is; every other error wraps errTokenFile.
func (s tokenStore) Update(ctx context.Context, change stateChange) error {
	unlock, err := s.storage.Lock(ctx)
	if err != nil {
		return tokenFileError(err)
	}
	return errors.Join(s.update(change), tokenFileError(unlock()))
}

func (s tokenStore) update(change stateChange) error {
	saved, _, err := s.load()
	if err != nil {
		return err
	}
	checkpoint := func(state tokenState) error {
		if saveErr := s.storage.Save(state); saveErr != nil {
			return tokenFileError(saveErr)
		}
		saved = state
		return nil
	}
	state, err := change(saved, checkpoint)
	if state.equal(saved) {
		return err
	}
	return errors.Join(err, checkpoint(state))
}

// Check writes the state back unchanged, so that a file that cannot be
// locked, read or replaced shows at startup. It reports whether there was
// no file before.
func (s tokenStore) Check(ctx context.Context) (bool, error) {
	unlock, err := s.storage.Lock(ctx)
	if err != nil {
		return false, tokenFileError(err)
	}
	created, err := s.rewrite()
	return created, errors.Join(err, tokenFileError(unlock()))
}

func (s tokenStore) rewrite() (bool, error) {
	state, created, err := s.load()
	if err != nil {
		return false, err
	}
	return created, tokenFileError(s.storage.Save(state))
}

// load returns an empty state, and true, when nothing was stored yet.
func (s tokenStore) load() (tokenState, bool, error) {
	state, err := s.storage.Load()
	if errors.Is(err, errNoTokenFile) {
		return tokenState{}, true, nil
	}
	return state, false, tokenFileError(err)
}

const (
	lockPollInterval = 50 * time.Millisecond
	// A login holds the lock for its two requests of at most 10 seconds each.
	// A holder that takes longer hangs, and must not stop the readings.
	lockWait = 30 * time.Second
)

type stateFile struct {
	path string
}

// Lock takes an exclusive flock on a file next to the state file: the state
// file itself is replaced on every save and cannot carry a lock. The lock is
// polled, since a blocking flock cannot be cancelled.
func (f stateFile) Lock(ctx context.Context) (func() error, error) {
	lock, err := os.OpenFile(f.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock of token file %s: %w", f.path, err)
	}
	if err = awaitLock(ctx, lock); err != nil {
		return nil, fmt.Errorf("lock token file %s: %w", f.path, errors.Join(err, lock.Close()))
	}
	return lock.Close, nil
}

func awaitLock(ctx context.Context, lock *os.File) error {
	timeout := time.After(lockWait)
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout:
			return errTokenFileLocked
		case <-time.After(lockPollInterval):
		}
	}
}

func (f stateFile) Load() (tokenState, error) {
	data, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return tokenState{}, errNoTokenFile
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
