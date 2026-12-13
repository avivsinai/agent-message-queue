package gatefacts

import (
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

const maxResolvedDirectories = 64

// ResolveDirectories adds logical and physical filesystem identities for
// directory changes and deletion parents to the pure gate facts. Missing or
// unresolved entries remain absent and therefore fail closed in the gate. It
// does not change the command or working tree.
//
// Scope: ambient shell state and symlink changes after this snapshot are not
// evidence. Approval reuse resolves and fingerprints a fresh snapshot, but a
// replacement after that check remains a check-to-run race.
func ResolveDirectories(facts gate.Facts) gate.Facts {
	facts.Repository.ResolvedWorktree = ""
	facts.ResolvedDirectories = nil
	directories, deletions := gate.PathOperands(facts)
	if len(directories)+len(deletions) == 0 || len(directories)+len(deletions) > maxResolvedDirectories {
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
	facts.ResolvedDirectories = make(map[string]gate.ResolvedDirectory, len(directories)+len(deletions))
	for _, operand := range directories {
		if !resolvableOperand(cwd, operand) {
			continue
		}
		path := absolutePreservingParents(cwd, operand)
		key := filepath.Clean(path)
		resolveDirectory(facts.ResolvedDirectories, key, key, path)
	}
	for _, operand := range deletions {
		if !resolvableOperand(cwd, operand) {
			continue
		}
		parent := rawParentPath(absolutePreservingParents(cwd, operand))
		key := filepath.Clean(parent)
		resolveDirectory(facts.ResolvedDirectories, key, key, parent)
	}
	return facts
}

func resolvableOperand(cwd, operand string) bool {
	return cwd != "" && filepath.IsAbs(cwd) && !strings.ContainsAny(operand, "\x00\x02\x03\x04*?[") && !strings.HasPrefix(operand, "~")
}

func absolutePreservingParents(cwd, operand string) string {
	if filepath.IsAbs(operand) {
		return operand
	}
	return cwd + string(filepath.Separator) + operand
}

func resolveDirectory(directories map[string]gate.ResolvedDirectory, key, logicalPath, physicalPath string) {
	logical, logicalErr := filepath.EvalSymlinks(logicalPath)
	physical, physicalErr := filepath.EvalSymlinks(physicalPath)
	if logicalErr != nil || physicalErr != nil || !filepath.IsAbs(logical) || !filepath.IsAbs(physical) {
		delete(directories, key)
		return
	}
	resolved := gate.ResolvedDirectory{Logical: logical, Physical: physical}
	if previous, ok := directories[key]; ok && previous != resolved {
		delete(directories, key)
		return
	}
	directories[key] = resolved
}

func rawParentPath(path string) string {
	path = strings.TrimRight(path, string(filepath.Separator))
	if path == "" {
		return string(filepath.Separator)
	}
	index := strings.LastIndex(path, string(filepath.Separator))
	if index < 0 {
		return "."
	}
	if index == 0 {
		return string(filepath.Separator)
	}
	return path[:index]
}
