package fsq

import "sync"

// WriteGuardFunc gates a queue write under root and returns a release hook
// invoked after the durable mutation finishes.
type WriteGuardFunc func(root string) (func(), error)

var (
	writeGuardMu sync.RWMutex
	writeGuardFn WriteGuardFunc
)

// RegisterWriteGuard installs the process-wide write guard checked before queue
// mutations. It may be called at most once with a non-nil guard; passing nil or
// calling it twice panics. If no guard is registered, writes are not fenced.
func RegisterWriteGuard(fn WriteGuardFunc) {
	if fn == nil {
		panic("fsq: RegisterWriteGuard guard is nil")
	}
	writeGuardMu.Lock()
	defer writeGuardMu.Unlock()
	if writeGuardFn != nil {
		panic("fsq: RegisterWriteGuard called twice")
	}
	writeGuardFn = fn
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
