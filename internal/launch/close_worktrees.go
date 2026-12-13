package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	reason  string
}

type closeWorktreeAction struct {
	entry   workspace.WorktreeAuditEntry
	project string
}

func finishCloseWorktrees(req LayoutCloseRequest, r *LayoutCloseResult, candidates []closeWorktreeCandidate, candidateErr error) {
	if !req.RemoveWorktrees || r.Outcome != string(OutcomeClosed) && r.Outcome != string(OutcomeWouldClose) {
		return
	}
	defer func() {
		sort.Slice(r.Worktrees, func(i, j int) bool { return r.Worktrees[i].Path < r.Worktrees[j].Path })
	}()
	if candidateErr != nil {
		r.WorktreeError = candidateErr.Error()
		for _, candidate := range candidates {
			reason := candidate.reason
			if reason == "" {
				reason = "ticket_unverified"
			}
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: candidate.path, Outcome: "kept", Reason: reason})
		}
		return
	}
	projects := make(map[string][]closeWorktreeCandidate)
	for _, candidate := range candidates {
		if candidate.reason != "" {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: candidate.path, Outcome: "kept", Reason: candidate.reason})
			continue
		}
		projects[candidate.project] = append(projects[candidate.project], candidate)
	}
	roots := make([]string, 0, len(projects))
	for root := range projects {
		roots = append(roots, root)
	}
	sort.Strings(roots)
	auditFn := req.AuditWorktrees
	if auditFn == nil {
		auditFn = workspace.AuditWorktrees
	}
	audits := make(map[string]workspace.WorktreeAudit, len(roots))
	var auditErrors []error
	for _, root := range roots {
		audit, auditErr := auditFn(context.Background(), root)
		if auditErr != nil {
			auditErrors = append(auditErrors, fmt.Errorf("audit worktrees in %q: %w", root, auditErr))
			continue
		}
		audits[root] = audit
	}
	if len(auditErrors) > 0 {
		r.WorktreeError = errors.Join(auditErrors...).Error()
		for _, root := range roots {
			for _, candidate := range projects[root] {
				r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: candidate.path, Outcome: "kept", Reason: "audit_failed"})
			}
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
		for _, candidate := range projects[root] {
			entry, ok := entries[filepath.Clean(candidate.path)]
			if !ok {
				r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: candidate.path, Outcome: "kept", Reason: "worktree_not_registered"})
				continue
			}
			actions = append(actions, closeWorktreeAction{entry: entry, project: audit.RepoRoot})
		}
	}
	removeFn := req.RemoveWorktree
	if removeFn == nil {
		removeFn = runCloseWorktreeRemove
	}
	var used map[string]bool
	var otherSessionErr error
	if !req.DryRun && len(actions) > 0 {
		used, otherSessionErr = otherSessionWorktreePaths(req)
		if otherSessionErr != nil {
			r.WorktreeError = otherSessionErr.Error()
		}
	}
	for _, action := range actions {
		entry := action.entry
		if !entry.Removable() {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "kept", Reason: closeWorktreeKeepReason(entry)})
			continue
		}
		if req.DryRun {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "would_remove"})
			continue
		}
		if otherSessionErr != nil {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "kept", Reason: "other_session_unverified"})
			continue
		}
		usedByOther, err := closeWorktreePathUsed(entry.Path, used)
		if err != nil {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "kept", Reason: "other_session_unverified"})
			continue
		}
		if usedByOther {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "kept", Reason: "used_by_other_session"})
			continue
		}
		reason, err := removeFn(context.Background(), action.project, entry)
		if err != nil {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "kept", Reason: "remove_failed: " + err.Error()})
			continue
		}
		if reason != "" {
			r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "kept", Reason: reason})
			continue
		}
		r.Worktrees = append(r.Worktrees, LayoutCloseWorktree{Path: entry.Path, Outcome: "removed"})
	}
}

func closeWorktreeCandidates(req LayoutCloseRequest, targets []LayoutCloseTarget) ([]closeWorktreeCandidate, error) {
	project := ""
	if req.ProjectRoot != "" {
		var err error
		project, _, err = canonicalDirectory(req.ProjectRoot)
		if err != nil {
			return nil, fmt.Errorf("resolve close project: %w", err)
		}
	}
	seen := make(map[string]bool)
	var candidates []closeWorktreeCandidate
	for _, target := range targets {
		ticket, err := LoadExecutionTicket(req.Root, target.Handle)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return candidates, fmt.Errorf("read execution ticket for %s: %w", target.Handle, err)
		}
		path := filepath.Clean(ticket.Cwd)
		if ticket.ProjectRoot == "" || ticket.Cwd == "" || seen[path] {
			continue
		}
		seen[path] = true
		candidate := closeWorktreeCandidate{project: ticket.ProjectRoot, path: path}
		if project == "" || filepath.Clean(ticket.ProjectRoot) != project {
			candidate.reason = "ticket_project_mismatch"
		}
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		return candidates, nil
	}
	used, err := otherSessionWorktreePaths(req)
	if err != nil {
		for i := range candidates {
			if candidates[i].reason == "" {
				candidates[i].reason = "other_session_unverified"
			}
		}
		return candidates, err
	}
	for i := range candidates {
		if candidates[i].reason != "" {
			continue
		}
		usedByOther, err := closeWorktreePathUsed(candidates[i].path, used)
		switch {
		case err != nil:
			candidates[i].reason = "other_session_unverified"
		case usedByOther:
			candidates[i].reason = "used_by_other_session"
		}
	}
	return candidates, nil
}

func closeWorktreePathUsed(candidate string, used map[string]bool) (bool, error) {
	candidate = filepath.Clean(candidate)
	canonicalCandidate, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return false, err
	}
	candidateForms := []string{candidate, canonicalCandidate}
	for path := range used {
		path = filepath.Clean(path)
		pathForms := []string{path}
		if canonical, err := filepath.EvalSymlinks(path); err == nil && canonical != path {
			pathForms = append(pathForms, canonical)
		}
		for _, candidateForm := range candidateForms {
			for _, pathForm := range pathForms {
				rel, err := filepath.Rel(candidateForm, pathForm)
				if err == nil && (rel == "." || filepath.IsLocal(rel)) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func otherSessionWorktreePaths(req LayoutCloseRequest) (map[string]bool, error) {
	current, err := canonicalIdentity(req.Root.Base())
	if err != nil {
		return nil, err
	}
	listRoots := req.LaunchRoots
	if listRoots == nil {
		listRoots = RegisteredLaunchRoots
	}
	hints, err := listRoots()
	if err != nil {
		return nil, fmt.Errorf("list registered sessions: %w", err)
	}
	used := make(map[string]bool)
	for _, hint := range hints {
		if hint.Problem != "" {
			return nil, fmt.Errorf("read registered session %s: %s", hint.Root, hint.Problem)
		}
		if hint.Root == current {
			continue
		}
		paths, err := executionWorktreePaths(hint)
		if err != nil {
			return nil, err
		}
		for path := range paths {
			used[path] = true
		}
	}
	return used, nil
}

func executionWorktreePaths(hint LaunchRoot) (map[string]bool, error) {
	identity, err := stableTreeIdentity(hint.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect registered session %s: %w", hint.Root, err)
	}
	if !fsq.SamePersistedTreeIdentity(hint.RootIdentity, identity) {
		return nil, fmt.Errorf("registered session %s changed identity", hint.Root)
	}
	snapshot, err := fsq.SnapshotDeliveryRoot(hint.Root)
	if err != nil {
		return nil, err
	}
	root, err := fsq.OpenDeliveryRoot(hint.Root, snapshot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	entries, err := root.ReadDir(executionDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list execution tickets in %s: %w", hint.Root, err)
	}
	used := make(map[string]bool)
	for _, entry := range entries {
		handle, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		if err := fsq.ValidateHandle(handle); err != nil {
			return nil, fmt.Errorf("invalid execution ticket name %q in %s", entry.Name(), hint.Root)
		}
		ticket, err := LoadExecutionTicket(root, handle)
		if err != nil {
			return nil, fmt.Errorf("read execution ticket %s in %s: %w", handle, hint.Root, err)
		}
		used[filepath.Clean(ticket.Cwd)] = true
	}
	return used, nil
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

func runCloseWorktreeRemove(ctx context.Context, project string, entry workspace.WorktreeAuditEntry) (string, error) {
	return workspace.RemoveWorktree(ctx, project, entry)
}
