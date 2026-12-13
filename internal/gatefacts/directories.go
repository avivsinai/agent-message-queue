package gatefacts

import (
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

const maxResolvedDirectories = 64

// ResolveDirectories adds filesystem identities for directory changes to the
// pure gate facts. Missing or unresolved entries remain absent and therefore
// fail closed in the gate. It does not change the command or working tree.
func ResolveDirectories(facts gate.Facts) gate.Facts {
	facts.Repository.ResolvedWorktree = ""
	facts.ResolvedDirectories = nil
	operands := gate.DirectoryOperands(facts)
	if len(operands) == 0 || len(operands) > maxResolvedDirectories {
		return facts
	}
	root := facts.Repository.Worktree
	cwd := facts.Cwd
	if root == "" {
		root = cwd
	}
	if cwd == "" {
		cwd = root
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil && filepath.IsAbs(resolved) {
		facts.Repository.ResolvedWorktree = resolved
	}
	facts.ResolvedDirectories = make(map[string]string, len(operands))
	for _, operand := range operands {
		if cwd == "" || !filepath.IsAbs(cwd) || strings.ContainsAny(operand, "\x00\x02\x03\x04*?[") || strings.HasPrefix(operand, "~") {
			continue
		}
		path := operand
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		path = filepath.Clean(path)
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || !filepath.IsAbs(resolved) {
			delete(facts.ResolvedDirectories, path)
			continue
		}
		facts.ResolvedDirectories[path] = resolved
	}
	return facts
}
