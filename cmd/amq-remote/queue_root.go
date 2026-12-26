package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// requireQueue refuses a root that holds no queue, before command writes
// anything there: an endpoint on a mistyped path, or on a disk that is not
// connected, would run and never get a message. The machine root is the one
// exception: AMQ itself names it, and its first endpoint makes its queue. A
// root whose queue is damaged or cannot be read is not refused here; the
// command reports it.
func requireQueue(command, root string) error {
	if isMachineRoot(root) {
		return nil
	}
	why, creatable := noQueue(root)
	if why == "" {
		return nil
	}
	if creatable {
		waits, err := awaitsQueue(root)
		if err != nil {
			return err
		}
		if waits {
			why, creatable = "the queue that amq-zap moves there has not arrived", false
		}
	}
	create := ""
	if creatable {
		create = ". To make a new queue there, name its agents: amq init --root " + shQuote(root) + " --agents claude,codex"
	}
	return protocol.Refuse(protocol.CodeInvalid,
		"%s: no AMQ queue at %s: %s; nothing was made there. Correct the path in --root or AM_ROOT, or connect the disk that holds it%s",
		command, root, why, create)
}

// isMachineRoot reports whether root is the machine root, ~/.amq/remote/root.
func isMachineRoot(root string) bool {
	m, err := binding.MachineRoot()
	return err == nil && sameRoot(root, m)
}

// awaitsQueue reports whether root, or the nearest folder above it that amq-zap
// registered, waits for the queue that amq-zap moves there. Such a folder must
// stay as it is until the queue arrives. The error is the one of the admission
// gate: the binding is unreadable or belongs to another folder.
func awaitsQueue(root string) (bool, error) {
	for dir := filepath.Clean(root); ; {
		marker, bound, err := zapgate.LoadMarker(dir)
		if err != nil && !errors.Is(err, syscall.ENOTDIR) {
			return false, err
		}
		if bound {
			if err := zapgate.VerifyBinding(dir, marker); err != nil {
				return false, err
			}
			// The binding stays after the queue arrived.
			why, _ := noQueue(dir)
			return why != "", nil
		}
		// A queue without a binding waits for nothing.
		if _, err := os.Lstat(filepath.Join(dir, "meta", "config.json")); err == nil {
			return false, nil
		}
		// The folder above a link is the one above its target.
		if physical, err := filepath.EvalSymlinks(dir); err == nil {
			dir = physical
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false, nil
		}
		dir = parent
	}
}

// noQueue says why root holds no queue, or "" when it holds one, holds a
// damaged one, or cannot be read. creatable is false when amq init cannot make
// a queue at the path as it is.
func noQueue(root string) (why string, creatable bool) {
	info, err := os.Stat(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if link := brokenLink(root); link != "" {
			return "the link " + link + " leads to a folder that does not exist", false
		}
		return "the folder does not exist", true
	case err != nil:
		return "", false
	case !info.IsDir():
		return "it is not a folder", false
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return "", false
	}
	dir, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return "", false
	}
	defer func() { _ = dir.Close() }()
	layout, err := dir.ClassifyLayout()
	switch layout {
	case fsq.LayoutInitialized:
		return "", false
	case fsq.LayoutEmpty:
		return "the folder is empty", true
	}
	// A roster without agents/ is a queue that lost a part.
	if _, err := os.Lstat(filepath.Join(root, "meta", "config.json")); err == nil {
		return "", false
	}
	if err != nil {
		if info, err := os.Stat(filepath.Join(root, "agents")); err == nil && !info.IsDir() {
			return "agents in it is not a folder", false
		}
		return "", false
	}
	return "the folder has no agents folder", true
}

// brokenLink returns the symlink that keeps the missing path from being made:
// path itself, or the nearest folder above it, when its target is missing.
func brokenLink(path string) string {
	for dir := path; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(dir); err == nil {
			if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
				return dir
			}
			return ""
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}
