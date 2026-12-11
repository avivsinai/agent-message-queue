// Package zapfence provides a process-wide write fence that prevents
// portable-state mutations on a registered zap slot without admission.
// It sits in the fsq write primitives and catches any write site that
// missed its Admit call.
package zapfence

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// ErrUnadmitted is returned when a write targets a registered zap slot
// but the calling process holds no admission for that slot's family base.
var ErrUnadmitted = errors.New("ZAP_UNADMITTED")

// familyBase returns the family base for root R: if R/../agents is a
// directory (the kernel resolves ".." after following symlinks), B is
// R/..; otherwise B is R. The string is built without filepath.Join or
// Clean so the kernel resolves the parent after any symlink in R.
func familyBase(root string) string {
	candidate := root + "/../agents"
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		return root + "/.."
	}
	return root
}

// treeID is a lightweight dev+ino pair used to key the hold registry.
type treeID struct {
	dev uint64
	ino uint64
}

// registry tracks which family bases this process holds admission for.
var registry = struct {
	sync.Mutex
	holds map[treeID]int
}{holds: make(map[treeID]int)}

// statID returns the dev+ino of a path, or an error.
func statID(path string) (treeID, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return treeID{}, err
	}
	return treeID{dev: uint64(st.Dev), ino: st.Ino}, nil
}

// Hold records that this process holds admission for the family base
// containing root. It is called by zapgate.Admit after the gate check.
func Hold(root string) {
	base := familyBase(root)
	id, err := statID(base)
	if err != nil {
		return
	}
	registry.Lock()
	registry.holds[id]++
	registry.Unlock()
}

// Drop releases one hold on the family base containing root.
func Drop(root string) {
	base := familyBase(root)
	id, err := statID(base)
	if err != nil {
		return
	}
	registry.Lock()
	if registry.holds[id] > 0 {
		registry.holds[id]--
		if registry.holds[id] == 0 {
			delete(registry.holds, id)
		}
	}
	registry.Unlock()
}

// held reports whether this process holds admission for the family base
// containing root.
func held(root string) bool {
	base := familyBase(root)
	id, err := statID(base)
	if err != nil {
		return false
	}
	registry.Lock()
	n := registry.holds[id]
	registry.Unlock()
	return n > 0
}

// Guard is called by every portable-state mutation. It finds the family
// base B for root. If B has no zap-binding marker, it returns a no-op
// release. If the marker exists, it returns an error unless this process
// holds B. The release function runs after the mutation's last durable
// step.
func Guard(root string) (release func(), err error) {
	base := familyBase(root)
	markerPath := filepath.Join(base, "meta", "zap-binding")
	if _, err := os.Stat(markerPath); os.IsNotExist(err) {
		// Unregistered: no fence needed.
		return func() {}, nil
	}
	// Registered: this process must hold the family base.
	if !held(root) {
		return nil, fmt.Errorf("%w: %s is a registered zap slot and this write holds no admission; run the command again, and report an AMQ defect if it repeats", ErrUnadmitted, root)
	}
	return func() {}, nil
}
