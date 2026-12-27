package inventory

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/route"
)

const (
	Canonical = "canonical"
	Legacy    = "legacy_name"
)

// CanonicalName reports whether name is a porcelain session spelling.
func CanonicalName(name string) bool {
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return name != ""
}

// isSafeLegacySessionName reports whether name is a safe single-component
// legacy spelling (uppercase and/or dotted) that session list may report.
// Separators, `.`, and `..` are never legacy. Listing a legacy name
// does not let a caller create it.
func isSafeLegacySessionName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	if CanonicalName(name) {
		return false
	}
	hasUpper, hasDot := false, false
	for _, r := range name {
		switch {
		case r == '.':
			hasDot = true
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		}
	}
	return hasUpper || hasDot
}

// SessionKind reports the kind of a session directory, or why a listing
// skips it. No label supplied by another host selects a directory.
func SessionKind(base, name string) (kind, reason string) {
	path := filepath.Join(base, name)
	info, err := os.Lstat(path)
	switch {
	case err != nil:
		return "", "unreadable"
	case info.Mode()&os.ModeSymlink != 0:
		return "", "symlink"
	case !info.IsDir():
		return "", "not_a_directory"
	case route.ValidateSessionRoot(path) != nil:
		return "", "not_a_session"
	case CanonicalName(name):
		return Canonical, ""
	case isSafeLegacySessionName(name):
		return Legacy, ""
	default:
		return "", "non_canonical_name"
	}
}
