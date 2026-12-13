package workspace

import (
	"context"
	"strings"
)

// RemoveWorktree performs the final safety checks for one audited worktree and
// removes it without force. A nonempty reason means the worktree was kept.
// Errors describe checks that could not be completed; they also keep it.
func RemoveWorktree(ctx context.Context, projectDir string, entry WorktreeAuditEntry) (string, error) {
	if !entry.Removable() {
		return "not_removable", nil
	}
	argv := RemoveCommandArgv(projectDir, entry.Path)
	if argv == nil {
		return "remove_path_invalid", nil
	}
	overrides, err := worktreeFilterOverrides(ctx, projectDir)
	if err != nil {
		return "", err
	}
	perWorktreeConfig, err := worktreeConfigExtensionEnabled(ctx, projectDir, overrides)
	if err != nil {
		return "", err
	}
	if perWorktreeConfig {
		overrides, err = worktreeFilterOverrides(ctx, entry.Path)
		if err != nil {
			return "", err
		}
	}

	head, err := runWorktreeGitWithOverrides(ctx, entry.Path, gitWorkspaceConfig, false, overrides,
		"rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	if !validWorktreeCommit(entry.Commit) || strings.TrimSpace(string(head)) != entry.Commit {
		return "head_moved", nil
	}
	hidden, err := runWorktreeGitWithOverrides(ctx, entry.Path, gitWorkspaceConfig, false, overrides, "ls-files", "-v")
	if err != nil {
		return "", err
	}
	if hasHiddenWorktreeChanges(string(hidden)) {
		return "hidden_changes", nil
	}
	status, err := runWorktreeGitWithOverrides(ctx, entry.Path, gitWorkspaceConfig, false, overrides,
		"--no-optional-locks", "status", "--ignore-submodules=none", "--porcelain=v2", "--branch",
		"--ignored=matching", "--untracked-files=all")
	if err != nil {
		return "", err
	}
	if removalStatusHead(string(status)) != entry.Commit {
		return "head_moved", nil
	}
	if reason := removalStatusReason(string(status)); reason != "" {
		return reason, nil
	}
	if _, err := runWorktreeGitWithOverrides(ctx, projectDir, gitWorkspaceConfig, false, overrides, argv[1:]...); err != nil {
		return "", err
	}
	return "", nil
}

func removalStatusHead(status string) string {
	for line := range strings.Lines(status) {
		if oid, ok := strings.CutPrefix(line, "# branch.oid "); ok {
			return strings.TrimSpace(oid)
		}
	}
	return ""
}

func removalStatusReason(status string) (reason string) {
	for line := range strings.Lines(status) {
		if strings.HasPrefix(line, "# ") {
			continue
		}
		if strings.HasPrefix(line, "!! ") || strings.HasPrefix(line, "! ") {
			if reason == "" {
				reason = "ignored_files"
			}
			continue
		}
		if strings.TrimSpace(line) != "" {
			return "dirty_or_untracked"
		}
	}
	return reason
}

func hasHiddenWorktreeChanges(files string) bool {
	for line := range strings.Lines(files) {
		if line == "" {
			continue
		}
		tag := line[0]
		if tag == 'S' || tag >= 'a' && tag <= 'z' {
			return true
		}
	}
	return false
}
