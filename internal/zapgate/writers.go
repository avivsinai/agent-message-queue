package zapgate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// The family lock decides whether to refuse. Existing lifetime locks supply
// diagnostic hints only. Never create a lock file to identify a writer.
func writersActive(base string) error {
	children, _ := directChildRoots(base)
	var names []string
	remote := ""
	seen := map[string]bool{}
	probe := func(path, name string) (held bool) {
		if seen[name] {
			return false
		}
		if active, err := ProbeWriterActive(path); err == nil && active {
			names = append(names, name)
			seen[name] = true
			return true
		}
		return false
	}
	for _, root := range append([]string{base}, children...) {
		probe(filepath.Join(root, "bridge", "up.pid"), "amq-bridge up")
		probe(filepath.Join(root, "extensions", "chat-watch", "run.lock"), "amq-chatwatch")
		// The endpoint owns its request store for as long as it runs.
		if probe(filepath.Join(root, "extensions", "remote", "v1", "owner.lock"), "amq-remote") {
			remote = root
		}
		agents, _ := os.ReadDir(filepath.Join(root, "agents"))
		for _, a := range agents {
			if a.IsDir() {
				probe(filepath.Join(root, "agents", a.Name(), "extensions", "acp-host", "host.lock"), "amq-acp host")
			}
		}
	}
	return &WritersActiveError{Root: base, Name: strings.Join(names, ", "), Remote: remote}
}

func ProbeWriterActive(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, os.ErrInvalid
	}
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Close() }()
	available, err := lock.TryLockShared(file)
	return !available, err
}
