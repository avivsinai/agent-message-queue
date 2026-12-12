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

// Each admission pins its directory until release. A removed directory's
// inode cannot be reused to authorize a different queue while it is pinned.
var registry = struct {
	sync.Mutex
	holds map[*os.File]os.FileInfo
}{holds: make(map[*os.File]os.FileInfo)}

// Hold records a verified open directory for one admission or writer lease.
func Hold(base *os.File, info os.FileInfo) {
	registry.Lock()
	registry.holds[base] = info
	registry.Unlock()
}

// Drop forgets the exact admission without resolving the path again.
func Drop(base *os.File) {
	registry.Lock()
	delete(registry.holds, base)
	registry.Unlock()
	_ = base.Close()
}

func held(root string) bool {
	info, err := os.Stat(root)
	if err != nil {
		return false
	}
	registry.Lock()
	defer registry.Unlock()
	for _, pinned := range registry.holds {
		if os.SameFile(info, pinned) {
			return true
		}
	}
	return false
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
		return requireHold(base)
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
	return requireHold(base)
}

func noRelease() {}

func requireHold(root string) (func(), error) {
	if !held(root) {
		return nil, fmt.Errorf("%w: %s is a registered zap slot and this write holds no admission; run the command again, and report an AMQ defect if it repeats", ErrUnadmitted, root)
	}
	return noRelease, nil
}
