package fsq

import (
	"errors"
	"sync"
)

// ErrWriteUnadmitted is returned by a registered write guard when a queue
// write targets a fenced root without admission.
var ErrWriteUnadmitted = errors.New("write unadmitted")

// WriteGuardFunc gates a queue write under root and returns a release hook
// invoked after the durable mutation finishes.
type WriteGuardFunc func(root string) (func(), error)

var (
	writeGuardMu sync.RWMutex
	writeGuardFn WriteGuardFunc
)

// RegisterWriteGuard installs a process-wide write guard checked before queue
// mutations. Passing nil clears the guard.
func RegisterWriteGuard(fn WriteGuardFunc) {
	writeGuardMu.Lock()
	writeGuardFn = fn
	writeGuardMu.Unlock()
}

func noWriteGuardRelease() {}

func guardWrite(root string) (func(), error) {
	writeGuardMu.RLock()
	fn := writeGuardFn
	writeGuardMu.RUnlock()
	if fn == nil {
		return noWriteGuardRelease, nil
	}
	release, err := fn(root)
	if err != nil {
		return nil, err
	}
	if release == nil {
		return noWriteGuardRelease, nil
	}
	return release, nil
}
