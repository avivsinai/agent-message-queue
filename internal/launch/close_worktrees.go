package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// LayoutCloseWorktree reports the disposal of one seat worktree. A failed
// removal leaves the worktree in place and does not change the close outcome.
type LayoutCloseWorktree struct {
	Path    string `json:"path"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

type closeWorktreeCandidate struct {
	project string
	path    string
}

type closeWorktreeAction struct {
	entry   workspace.WorktreeAuditEntry
	project string
	argv    []string
}

func finishCloseWorktrees(req LayoutCloseRequest, r *LayoutCloseResult) {
	if !req.RemoveWorktrees || r.Outcome != string(OutcomeClosed) && r.Outcome != string(OutcomeWouldClose) {
		return
	}
	candidates, err := closeWorktreeCandidates(req.Root, r.Targets)
	if err != nil {
		r.WorktreeError = err.Error()
		for _, candidate := range candidates {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: candidate.path, Outcome: "kept", Reason: "ticket_unverified"})
		}
		return
	}
	auditFn := req.AuditWorktrees
	if auditFn == nil {
		auditFn = workspace.AuditWorktrees
	}
	projects := make(map[string][]string)
	for _, candidate := range candidates {
		projects[candidate.project] = append(projects[candidate.project], candidate.path)
	}
	roots := make([]string, 0, len(projects))
	for root := range projects {
		roots = append(roots, root)
	}
	sort.Strings(roots)
	audits := make(map[string]workspace.WorktreeAudit, len(roots))
	var auditErrors []error
	for _, root := range roots {
		audit, auditErr := auditFn(context.Background(), root)
		if auditErr != nil {
			auditErrors = append(auditErrors, fmt.Errorf("audit worktrees in %s: %w", root, auditErr))
			continue
		}
		audits[root] = audit
	}
	if len(auditErrors) > 0 {
		r.WorktreeError = errors.Join(auditErrors...).Error()
		for _, candidate := range candidates {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: candidate.path, Outcome: "kept", Reason: "audit_failed"})
		}
		return
	}

	var actions []closeWorktreeAction
	for _, root := range roots {
		audit := audits[root]
		entries := make(map[string]workspace.WorktreeAuditEntry, len(audit.Worktrees))
		for _, entry := range audit.Worktrees {
			entries[filepath.Clean(entry.Path)] = entry
		}
		for _, path := range projects[root] {
			entry, ok := entries[filepath.Clean(path)]
			if !ok {
				r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: path, Outcome: "kept", Reason: "worktree_not_registered"})
				continue
			}
			action := closeWorktreeAction{entry: entry, project: audit.RepoRoot}
			if entry.Removable() {
				action.argv = workspace.RemoveCommandArgv(audit.RepoRoot, entry.Path)
			}
			actions = append(actions, action)
		}
	}
	removeFn := req.RemoveWorktree
	if removeFn == nil {
		removeFn = runCloseWorktreeRemove
	}
	for _, action := range actions {
		entry := action.entry
		if !entry.Removable() {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "kept", Reason: closeWorktreeKeepReason(entry)})
			continue
		}
		if action.argv == nil {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "kept", Reason: "remove_path_invalid"})
			continue
		}
		if req.DryRun {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "would_remove"})
			continue
		}
		if err := removeFn(context.Background(), action.project, action.argv); err != nil {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "kept", Reason: "remove_failed: " + err.Error()})
			continue
		}
		r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "removed"})
	}
	sort.Slice(r.Worktrees, func(i, j int) bool { return r.Worktrees[i].Path < r.Worktrees[j].Path })
}

func closeWorktreeCandidates(root *fsq.DeliveryRoot, targets []LayoutCloseTarget) ([]closeWorktreeCandidate, error) {
	seen := make(map[closeWorktreeCandidate]bool)
	var candidates []closeWorktreeCandidate
	for _, target := range targets {
		ticket, err := LoadExecutionTicket(root, target.Handle)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return candidates, fmt.Errorf("read execution ticket for %s: %w", target.Handle, err)
		}
		candidate := closeWorktreeCandidate{project: ticket.ProjectRoot, path: ticket.Cwd}
		if candidate.project == "" || candidate.path == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		candidates = append(candidates, candidate)
	}
	return candidates, nil
}

func closeWorktreeKeepReason(entry workspace.WorktreeAuditEntry) string {
	switch {
	case entry.Primary:
		return "primary_checkout"
	case entry.Bare:
		return "bare_repository"
	case entry.Prunable:
		return "prunable"
	case entry.Locked:
		if entry.LockReason != "" {
			return "locked: " + entry.LockReason
		}
		return "locked"
	case entry.Err != "":
		return "audit_failed: " + entry.Err
	case !entry.Merged:
		return "unmerged_or_unpushed"
	case entry.Dirty:
		return "dirty_or_untracked"
	default:
		return "not_removable"
	}
}

func runCloseWorktreeRemove(ctx context.Context, project string, argv []string) error {
	if len(argv) == 0 {
		return errors.New("empty worktree remove command")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = project
	output, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if detail := strings.TrimSpace(string(output)); detail != "" {
		return fmt.Errorf("%w: %s", err, detail)
	}
	return err
}
