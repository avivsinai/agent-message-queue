package thread

import (
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/route"
)

// ProjectRoots returns the base root first, then every session root.
func ProjectRoots(base string) ([]ScanRoot, error) {
	sessions, err := SessionRoots(base)
	if err != nil {
		return nil, err
	}
	return append([]ScanRoot{{Root: base}}, sessions...), nil
}

// SessionRoots lists the canonical sessions under base, sorted by name (as
// os.ReadDir returns them), with absolute paths, as amq session list reports
// them.
func SessionRoots(base string) ([]ScanRoot, error) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	roots := []ScanRoot{}
	for _, entry := range entries {
		name := entry.Name()
		if kind, _ := route.SessionKind(base, name); kind != route.Canonical {
			continue
		}
		path := filepath.Join(base, name)
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		roots = append(roots, ScanRoot{Session: name, Root: path})
	}
	return roots, nil
}
