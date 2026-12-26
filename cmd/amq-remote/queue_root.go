package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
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
	if !creatable {
		return protocol.Refuse(protocol.CodeInvalid, "%s: no AMQ queue at %s: %s; nothing was made there. Correct the path in --root or AM_ROOT", command, root, why)
	}
	return protocol.Refuse(protocol.CodeInvalid,
		"%s: no AMQ queue at %s: %s; nothing was made there. Correct the path in --root or AM_ROOT, or connect the disk that holds it. To make a new queue there, name its agents: amq init --root %s --agents claude,codex",
		command, root, why, shQuote(root))
}

// isMachineRoot reports whether root is the machine root, ~/.amq/remote/root.
func isMachineRoot(root string) bool {
	m, err := binding.MachineRoot()
	return err == nil && sameRoot(root, m)
}

// noQueue says why root holds no queue, or "" when it holds one, holds a
// damaged one, or cannot be read. creatable is false when no queue can be made
// at the path as it is.
func noQueue(root string) (why string, creatable bool) {
	info, err := os.Stat(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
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
	if err != nil {
		return "", false
	}
	switch layout {
	case fsq.LayoutEmpty:
		return "the folder is empty", true
	case fsq.LayoutForeign:
		// A roster without agents/ is a queue that lost a part.
		if _, err := os.Lstat(filepath.Join(root, "meta", "config.json")); err == nil {
			return "", false
		}
		return "the folder has no agents folder", true
	}
	return "", false
}
