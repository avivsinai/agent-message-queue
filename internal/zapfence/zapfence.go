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
	"strings"
	"sync"
)

// ErrUnadmitted is returned when a write targets a registered zap slot
// but the calling process holds no admission for that slot's family base.
var ErrUnadmitted = errors.New("ZAP_UNADMITTED")

// FamilyBase follows an existing alias before classifying its physical name.
// For a child that has not yet been created, inspect its existing parent.
func FamilyBase(root string) string {
	parent := root + "/.."
	name := filepath.Base(root)
	if info, err := os.Stat(parent + "/meta/config.json"); err != nil || !info.Mode().IsRegular() {
		if _, err := os.Lstat(root); !os.IsNotExist(err) {
			return root
		}
		parent = filepath.Dir(root)
		if info, err := os.Stat(parent + "/meta/config.json"); err != nil || !info.Mode().IsRegular() {
			return root
		}
	} else if physical, err := filepath.EvalSymlinks(root); err == nil {
		name = filepath.Base(physical)
	}
	if !SessionChildName(name) {
		return root
	}
	if info, err := os.Stat(parent + "/agents"); err != nil || !info.IsDir() {
		return root
	}
	if resolved, err := filepath.EvalSymlinks(parent); err == nil {
		return resolved
	}
	return root
}

// SessionChildName recognizes canonical and legacy session names, excluding base storage.
func SessionChildName(name string) bool {
	switch name {
	case "", ".", "..", "agents", "meta", "bridge", "extensions":
		return false
	}
	if strings.ContainsAny(name, "/\\") {
		return false
	}
	if strings.ContainsAny(name, ".ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
		return true
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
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
	base := FamilyBase(root)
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
	base := FamilyBase(root)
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
	base := FamilyBase(root)
	id, err := statID(base)
	if err != nil {
		return false
	}
	registry.Lock()
	n := registry.holds[id]
	registry.Unlock()
	return n > 0
}

// Guard pins unregistered writes against registration until the last durable step.
// Registered writes are already protected by admission or a writer lease.
func Guard(root string) (func(), error) {
	base := FamilyBase(root)
	meta := filepath.Join(base, "meta")
	info, err := os.Stat(meta)
	if os.IsNotExist(err) || err == nil && !info.IsDir() {
		return noRelease, nil
	}
	if err != nil {
		return nil, err
	}
	marker := filepath.Join(meta, "zap-binding")
	if _, err := os.Lstat(marker); err == nil {
		return requireHold(root)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(meta, "zap-register.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := flockShared(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	release := func() { _ = flockUnlock(f); _ = f.Close() }
	if _, err := os.Lstat(marker); os.IsNotExist(err) {
		return release, nil
	} else if err != nil {
		release()
		return nil, err
	}
	release()
	return requireHold(root)
}

func noRelease() {}

func requireHold(root string) (func(), error) {
	if !held(root) {
		return nil, fmt.Errorf("%w: %s is a registered zap slot and this write holds no admission; run the command again, and report an AMQ defect if it repeats", ErrUnadmitted, root)
	}
	return noRelease, nil
}
