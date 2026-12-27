package service

import (
	"context"
	"fmt"
	"sync"
)

const notReadyAfterUnavailablePolls = 5

// DeviceAvailability turns a device that stays unavailable into a failing
// readiness check. A service keeps polling such a device instead of
// terminating, so without this check the outage shows only in the log.
//
// It satisfies the Checker and Degrader interfaces of the health server.
type DeviceAvailability struct {
	name string

	mu      sync.Mutex
	polls   int
	lastErr error
}

func newDeviceAvailability(name string) *DeviceAvailability {
	return &DeviceAvailability{name: name}
}

func (a *DeviceAvailability) Name() string { return a.name }

func (a *DeviceAvailability) Check(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.polls < notReadyAfterUnavailablePolls {
		return nil
	}
	return fmt.Errorf("unavailable for %d polls in a row: %w", a.polls, a.lastErr)
}

// Degraded keeps a failing check from restarting the process: a restart does
// not bring the device back.
func (a *DeviceAvailability) Degraded() bool { return true }

func (a *DeviceAvailability) answered() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.polls, a.lastErr = 0, nil
}

func (a *DeviceAvailability) unavailable(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.polls++
	a.lastErr = err
}
