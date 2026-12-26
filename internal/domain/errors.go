package domain

import "errors"

// ErrDeviceUnavailable marks a read that failed because the device could not
// answer, as opposed to answering with something unusable. Services keep
// polling on it instead of terminating.
var ErrDeviceUnavailable = errors.New("device unavailable")
