package gatefacts

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

const maxResolvedDirectories = 64

// ResolveDirectories adds logical and physical filesystem identities for
// directory changes and deletion parents to the pure gate facts. Relative
// operations use the resolved directories established by earlier operations.
// Missing or unresolved entries stay empty and fail closed in the gate.
//
// Scope: ambient shell state and symlink changes after this snapshot are not
// evidence. Approval reuse resolves and fingerprints a fresh snapshot, but a
// replacement after that check remains a check-to-run race.
func ResolveDirectories(ctx context.Context, facts gate.Facts) gate.Facts {
	facts.Repository.ResolvedWorktree = ""
	facts.ResolvedDirectories = nil
	facts.DirectoryResolutionComplete = false
	operations := gate.PathOperations(facts)
	if len(operations) == 0 || len(operations) > maxResolvedDirectories {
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
	facts.ResolvedDirectories = make(map[string]gate.ResolvedDirectory, len(operations))
	complete := facts.Repository.ResolvedWorktree != ""
	logicalCwd, physicalCwd := cwd, cwd
	chain := gate.DirectoryChainTrusted(facts)
	for _, operation := range operations {
		switch operation.Kind {
		case gate.DirectoryChangeOperation:
			key, _, _ := gate.DirectoryResolutionTarget(facts.Cwd, operation.Operand)
			_, logicalTarget, _ := gate.DirectoryResolutionTarget(logicalCwd, operation.Operand)
			_, _, physicalTarget := gate.DirectoryResolutionTarget(physicalCwd, operation.Operand)
			valid := operation.Operand != "-" && !strings.HasPrefix(operation.Operand, "+") &&
				resolvableOperand(logicalCwd, operation.Operand) && resolvableOperand(physicalCwd, operation.Operand)
			resolved := valid && resolveDirectory(ctx, facts.ResolvedDirectories, key, logicalTarget, physicalTarget)
			complete = resolved && complete
			if resolved {
				// Bash keeps the unresolved logical cwd. Filesystem operations
				// start at the real target selected by that cd.
				logicalCwd = logicalTarget
				physicalCwd = facts.ResolvedDirectories[key].Logical
			} else {
				logicalCwd, physicalCwd = "", ""
			}
			if !chain {
				_, originalLogical, originalPhysical := gate.DirectoryResolutionTarget(cwd, operation.Operand)
				complete = resolvableOperand(cwd, operation.Operand) && resolveDirectory(ctx, facts.ResolvedDirectories, key+gate.OriginalCwdKey, originalLogical, originalPhysical) && complete
			}
		case gate.DeletionOperation:
			key, _, _, _ := gate.DeletionResolutionTarget(facts.Cwd, operation.Operand)
			_, logicalParent, _, _ := gate.DeletionResolutionTarget(logicalCwd, operation.Operand)
			_, _, physicalParent, _ := gate.DeletionResolutionTarget(physicalCwd, operation.Operand)
			valid := resolvableOperand(logicalCwd, operation.Operand) && resolvableOperand(physicalCwd, operation.Operand)
			complete = valid && resolveDirectory(ctx, facts.ResolvedDirectories, key, logicalParent, physicalParent) && complete
			if !chain {
				_, originalLogical, originalPhysical, _ := gate.DeletionResolutionTarget(cwd, operation.Operand)
				complete = resolvableOperand(cwd, operation.Operand) && resolveDirectory(ctx, facts.ResolvedDirectories, key+gate.OriginalCwdKey, originalLogical, originalPhysical) && complete
			}
		}
	}
	facts.DirectoryResolutionComplete = complete && !gate.AmbientCDPATHTargetChangesDecision(facts)
	return facts
}

func resolvableOperand(cwd, operand string) bool {
	if strings.ContainsAny(operand, "\x00\x02\x03\x04*?[") || strings.HasPrefix(operand, "~") {
		return false
	}
	return filepath.IsAbs(operand) || cwd != "" && filepath.IsAbs(cwd)
}

func resolveDirectory(ctx context.Context, directories map[string]gate.ResolvedDirectory, key, logicalPath, physicalPath string) bool {
	if ctx == nil || ctx.Err() != nil {
		directories[key] = gate.ResolvedDirectory{}
		return false
	}
	logical, logicalOK := resolvePath(ctx, logicalPath)
	physical, physicalOK := resolvePath(ctx, physicalPath)
	if !logicalOK || !physicalOK || !filepath.IsAbs(logical) || !filepath.IsAbs(physical) {
		directories[key] = gate.ResolvedDirectory{}
		return false
	}
	resolved := gate.ResolvedDirectory{Logical: logical, Physical: physical}
	// Operations in different directories can share a raw key. Keep each
	// resolution; the gate asks when any one is outside or unresolved.
	for n, slot := 0, key; ; n, slot = n+1, gate.AlternateKey(key, n+1) {
		previous, ok := directories[slot]
		if !ok {
			directories[slot] = resolved
			return true
		}
		if previous == resolved {
			return true
		}
	}
}

// resolvePath resolves the deepest existing ancestor and appends the missing
// tail. A missing component before .. stays unresolved because the filesystem
// cannot traverse through that component to reach the parent.
func resolvePath(ctx context.Context, path string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, true
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	// Bash's default logical cd removes dot and dot-dot textually. Apply that
	// normalization only after raw resolution failed, so an existing symlink
	// still controls the physical identity before the deepest-ancestor walk.
	cleaned := filepath.Clean(path)
	if cleaned != path {
		path = cleaned
		resolved, err = filepath.EvalSymlinks(path)
		if err == nil {
			return resolved, true
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", false
		}
	}
	trimmed := strings.TrimRight(path, string(filepath.Separator))
	if trimmed == "" {
		return "", false
	}
	var tail []string
	for current := trimmed; ; {
		if ctx == nil || ctx.Err() != nil {
			return "", false
		}
		if _, lstatErr := os.Lstat(current); !errors.Is(lstatErr, fs.ErrNotExist) {
			return "", false
		}
		base := filepath.Base(current)
		if base == ".." {
			return "", false
		}
		tail = append([]string{base}, tail...)
		parent := filepath.Dir(current)
		if parent == current {
			return "", false
		}
		resolved, err = filepath.EvalSymlinks(parent)
		if err == nil {
			if !filepath.IsAbs(resolved) {
				return "", false
			}
			parts := append([]string{resolved}, tail...)
			return filepath.Join(parts...), true
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", false
		}
		current = parent
	}
}
