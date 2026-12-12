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
)

// ErrUnadmitted is returned when a write targets a registered zap slot
// but the calling process holds no admission for that slot's family base.
var ErrUnadmitted = errors.New("ZAP_UNADMITTED")

// familyBase returns the family base for root R: if R/../agents is a
// directory (the kernel resolves ".." after following symlinks), B is
// R/..; otherwise B is R. The string is built without filepath.Join or
// Clean so the kernel resolves the parent after any symlink in R.
func familyBase(root string) string {
	parent := root + "/.."
	if info, err := os.Stat(parent + "/meta/config.json"); err != nil || info.IsDir() {
		return root
	}
	if info, err := os.Stat(parent + "/agents"); err != nil || !info.IsDir() {
		return root
	}
	name := filepath.Base(root)
	if !isSessionChildName(name) {
		return root
	}
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return root
	}
	return resolved
}

// isSessionChildName reports whether name is a valid session-child directory
// name: lowercase handle charset (a-z, 0-9, -, _), not a base-owned directory.
func isSessionChildName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	switch name {
	case "agents", "meta", "bridge", "extensions":
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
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
// base B for root, takes LOCK_SH on B/meta/zap-register.lock (O_CREATE),
// and re-stats the marker under the lock. If B has no zap-binding marker,
// it releases the lock and returns a no-op. If the marker exists, it
// returns an error unless this process holds B. The release function
// unlocks the register lock and runs after the mutation's last durable
// step.
func Guard(root string) (release func(), err error) {
	base := familyBase(root)
	// Take LOCK_SH on the register lock. This serializes with slot add
	// (which holds LOCK_EX). A write on an unregistered root must hold
	// this lock from its marker check to its last durable step, so that
	// slot add cannot register the root in between.
	// Only lock when meta/ already exists (every AMQ root has it).
	// Do NOT create directories here: that would interfere with
	// EnsureRootDirs' parent-sync tracking.
	regLockPath := filepath.Join(base, "meta", "zap-register.lock")
	if _, err := os.Stat(filepath.Join(base, "meta")); os.IsNotExist(err) {
		// No meta/ directory: root is not initialized, no fence needed.
		return func() {}, nil
	}
	regFile, regErr := os.OpenFile(regLockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if regErr != nil {
		return nil, fmt.Errorf("zapfence: open register lock: %w", regErr)
	}
	if err := flockShared(regFile); err != nil {
		_ = regFile.Close()
		return nil, fmt.Errorf("zapfence: lock register lock: %w", err)
	}
	releaseLock := func() {
		_ = flockUnlock(regFile)
		_ = regFile.Close()
	}
	// Check for the marker under the register lock.
	markerPath := filepath.Join(base, "meta", "zap-binding")
	if _, err := os.Stat(markerPath); os.IsNotExist(err) {
		// Unregistered: hold the lock until the mutation's last durable
		// step so slot add cannot register the root in between.
		return releaseLock, nil
	}
	// Registered: this process must hold the family base.
	if !held(root) {
		releaseLock()
		return nil, fmt.Errorf("%w: %s is a registered zap slot and this write holds no admission; run the command again, and report an AMQ defect if it repeats", ErrUnadmitted, root)
	}
	// Hold the register lock until the mutation's last durable step.
	return releaseLock, nil
}
