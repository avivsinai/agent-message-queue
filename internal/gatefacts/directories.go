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
	// A command that can create a path component (mkdir -p, ln -s) may make a
	// missing component a symlink, so .. after it is trusted only in a call made
	// of directory changes and checked deletions.
	dotDot := gate.PathCommandsOnly(facts)
	for _, operation := range operations {
		switch operation.Kind {
		case gate.DirectoryChangeOperation:
			key, _, _ := gate.DirectoryResolutionTarget(facts.Cwd, operation.Operand)
			_, logicalTarget, _ := gate.DirectoryResolutionTarget(logicalCwd, operation.Operand)
			_, _, physicalTarget := gate.DirectoryResolutionTarget(physicalCwd, operation.Operand)
			valid := operation.Operand != "" && operation.Operand != "-" && !strings.HasPrefix(operation.Operand, "+") &&
				resolvableOperand(logicalCwd, operation.Operand) && resolvableOperand(physicalCwd, operation.Operand)
			resolved := valid && resolveDirectory(ctx, facts.ResolvedDirectories, key, logicalTarget, physicalTarget, dotDot)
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
				complete = resolvableOperand(cwd, operation.Operand) && resolveDirectory(ctx, facts.ResolvedDirectories, key+gate.OriginalCwdKey, originalLogical, originalPhysical, dotDot) && complete
			}
		case gate.DeletionOperation:
			key, _, _, _ := gate.DeletionResolutionTarget(facts.Cwd, operation.Operand)
			_, logicalParent, _, _ := gate.DeletionResolutionTarget(logicalCwd, operation.Operand)
			_, _, physicalParent, _ := gate.DeletionResolutionTarget(physicalCwd, operation.Operand)
			valid := resolvableOperand(logicalCwd, operation.Operand) && resolvableOperand(physicalCwd, operation.Operand)
			complete = valid && resolveDirectory(ctx, facts.ResolvedDirectories, key, logicalParent, physicalParent, dotDot) && complete
			if !chain {
				_, originalLogical, originalPhysical, _ := gate.DeletionResolutionTarget(cwd, operation.Operand)
				complete = resolvableOperand(cwd, operation.Operand) && resolveDirectory(ctx, facts.ResolvedDirectories, key+gate.OriginalCwdKey, originalLogical, originalPhysical, dotDot) && complete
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

func resolveDirectory(ctx context.Context, directories map[string]gate.ResolvedDirectory, key, logicalPath, physicalPath string, dotDot bool) bool {
	if ctx == nil || ctx.Err() != nil {
		directories[key] = gate.ResolvedDirectory{}
		return false
	}
	logical, logicalOK := resolvePath(ctx, logicalPath, dotDot)
	physical, physicalOK := resolvePath(ctx, physicalPath, dotDot)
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
// tail. A missing component before .. stays unresolved when another command
// could replace that component with a symbolic link.
func resolvePath(ctx context.Context, path string, dotDot bool) (string, bool) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, true
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", false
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
		// Split the raw text: filepath.Dir would clean "link/.." away before
		// the link is followed. A missing component is created as a plain
		// directory or the command fails, so its . and .. apply to the
		// physical ancestor resolved below.
		volume := filepath.VolumeName(current)
		index := strings.LastIndexByte(current, filepath.Separator)
		if index < len(volume) {
			return "", false
		}
		base, parent := current[index+1:], current[:index]
		if base == ".." && !dotDot {
			return "", false
		}
		if index == len(volume) {
			parent = current[:index+1]
		}
		tail = append([]string{base}, tail...)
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
