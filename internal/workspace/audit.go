package workspace

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

const auditWorktreeConcurrency = 8

// WorktreeAudit is a read-only report of repository worktrees against origin's
// default branch. It never fetches, mutates repository state, or removes a
// worktree.
type WorktreeAudit struct {
	RepoRoot   string               `json:"repo_root"`
	BaseRef    string               `json:"base_ref,omitempty"`
	BaseCommit string               `json:"base_commit,omitempty"`
	Worktrees  []WorktreeAuditEntry `json:"worktrees"`
}

// WorktreeAuditEntry reports one worktree's merge and cleanliness state.
type WorktreeAuditEntry struct {
	Path       string `json:"path"`
	Commit     string `json:"commit,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Primary    bool   `json:"primary,omitempty"`
	Bare       bool   `json:"bare,omitempty"`
	Merged     bool   `json:"merged"`
	Dirty      bool   `json:"dirty"`
	Locked     bool   `json:"locked,omitempty"`
	LockReason string `json:"lock_reason,omitempty"`
	Prunable   bool   `json:"prunable,omitempty"`
	Err        string `json:"error,omitempty"`
}

// Removable reports whether a linked worktree is merged into origin's default
// branch, clean of modified and untracked files (including submodules),
// unlocked, present, and observed without error.
func (e WorktreeAuditEntry) Removable() bool {
	return !e.Primary && !e.Bare && !e.Prunable && !e.Locked && e.Err == "" && e.Merged && !e.Dirty
}

// RemoveCommandArgv returns the non-force command to run from projectDir.
// An explicit project-relative path prevents Git's worktree suffix matching.
func RemoveCommandArgv(projectDir, path string) []string {
	base := filepath.Clean(projectDir)
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	target, err := filepath.Rel(base, path)
	if err != nil || target == "." {
		return nil
	}
	return []string{"git", "worktree", "remove", "--", "./" + filepath.ToSlash(target)}
}

// AuditWorktrees inspects every worktree registered in projectRoot's Git
// repository without modifying any file or contacting a remote.
func AuditWorktrees(ctx context.Context, projectRoot string) (WorktreeAudit, error) {
	if strings.TrimSpace(projectRoot) == "" {
		return WorktreeAudit{}, worktreeError("worktree_identity_unreadable", "project root is required")
	}
	root, err := resolveAuditPath(projectRoot)
	if err != nil {
		return WorktreeAudit{}, worktreeError("worktree_identity_unreadable", "cannot resolve project root: %v", err)
	}
	records, err := worktreeRegistry(ctx, root)
	if err != nil {
		return WorktreeAudit{}, err
	}
	repoRoot := canonicalAuditPath(records[0].Path)
	baseRef, baseCommit, err := originDefaultBranch(ctx, repoRoot)
	if err != nil {
		return WorktreeAudit{}, err
	}
	audit := WorktreeAudit{
		RepoRoot:   repoRoot,
		BaseRef:    baseRef,
		BaseCommit: baseCommit,
		Worktrees:  make([]WorktreeAuditEntry, len(records)),
	}
	auditWorktreeRecord := func(i int, record gitWorktreeRecord) WorktreeAuditEntry {
		entryPath := canonicalAuditPath(record.Path)
		entry := WorktreeAuditEntry{
			Path:       entryPath,
			Commit:     record.Commit,
			Branch:     record.Branch,
			Primary:    i == 0,
			Bare:       record.Bare,
			Locked:     record.Locked,
			LockReason: record.LockReason,
			Prunable:   record.Prunable,
		}
		if entry.Bare || entry.Prunable {
			return entry
		}
		info, statErr := os.Stat(entryPath)
		if statErr != nil || !info.IsDir() {
			entry.Prunable = true
			return entry
		}
		facts, obsErr := observeAuditWorktree(ctx, record, entryPath)
		if obsErr != nil {
			entry.Err = obsErr.Error()
			return entry
		}
		entry.Commit = facts.Commit
		entry.Branch = facts.Branch
		entry.Dirty = facts.Dirty
		return entry
	}
	runBoundedAudit(len(records), auditWorktreeConcurrency, func(i int) {
		audit.Worktrees[i] = auditWorktreeRecord(i, records[i])
	})
	if baseCommit != "" {
		type reachability struct {
			merged bool
			err    error
		}
		uniqueCommits := make([]string, 0, len(audit.Worktrees))
		commitIndex := make(map[string]int, len(audit.Worktrees))
		for i := range audit.Worktrees {
			entry := &audit.Worktrees[i]
			if entry.Bare || entry.Prunable || entry.Err != "" || entry.Commit == "" {
				continue
			}
			if entry.Commit == baseCommit && ctx.Err() == nil {
				entry.Merged = true
				continue
			}
			if _, seen := commitIndex[entry.Commit]; !seen {
				commitIndex[entry.Commit] = len(uniqueCommits)
				uniqueCommits = append(uniqueCommits, entry.Commit)
			}
		}
		results := make([]reachability, len(uniqueCommits))
		runBoundedAudit(len(uniqueCommits), auditWorktreeConcurrency, func(i int) {
			merged, mergeErr := commitReachableFrom(ctx, repoRoot, uniqueCommits[i], baseCommit)
			results[i] = reachability{merged: merged, err: mergeErr}
		})
		for i := range audit.Worktrees {
			entry := &audit.Worktrees[i]
			idx, ok := commitIndex[entry.Commit]
			if !ok || entry.Bare || entry.Prunable || entry.Err != "" {
				continue
			}
			res := results[idx]
			if res.err != nil {
				entry.Err = res.err.Error()
			} else {
				entry.Merged = res.merged
			}
		}
	}
	// Keep the primary checkout first and order linked worktrees deterministically.
	if len(audit.Worktrees) > 2 {
		sort.Slice(audit.Worktrees[1:], func(i, j int) bool {
			return audit.Worktrees[i+1].Path < audit.Worktrees[j+1].Path
		})
	}
	return audit, nil
}

func runBoundedAudit(total, maxWorkers int, fn func(int)) {
	if total <= 0 {
		return
	}
	workers := min(total, maxWorkers)
	if workers <= 1 {
		for i := range total {
			fn(i)
		}
		return
	}
	jobs := make(chan int, total)
	for i := range total {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				fn(idx)
			}
		}()
	}
	wg.Wait()
}

// observeAuditWorktree uses --ignore-submodules=none so dirty submodules block
// removal without altering launch's observeWorktree contract.
func observeAuditWorktree(ctx context.Context, record gitWorktreeRecord, path string) (WorktreeFacts, error) {
	commit, err := runWorktreeGit(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		return WorktreeFacts{}, worktreeError("worktree_identity_unreadable", "cannot identify worktree HEAD: %v", err)
	}
	value := strings.TrimSpace(string(commit))
	if !validWorktreeCommit(value) {
		return WorktreeFacts{}, worktreeError("worktree_identity_unreadable", "worktree HEAD is not a full commit")
	}
	status, err := runWorktreeGit(ctx, path, "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "--no-optional-locks", "status", "--ignore-submodules=none", "--porcelain", "--untracked-files=all")
	if err != nil {
		return WorktreeFacts{}, worktreeError("worktree_identity_unreadable", "cannot observe worktree status: %v", err)
	}
	return WorktreeFacts{Branch: record.Branch, Commit: value, Dirty: len(bytes.TrimSpace(status)) != 0}, nil
}

func resolveAuditPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}
	return filepath.Clean(abs), nil
}

func canonicalAuditPath(path string) string {
	clean := filepath.Clean(path)
	if resolved, err := resolveAuditPath(clean); err == nil {
		return resolved
	}
	return clean
}

// originDefaultBranch resolves origin's local default-branch ref from
// refs/remotes/origin/HEAD without contacting a remote or guessing a branch.
func originDefaultBranch(ctx context.Context, repoRoot string) (string, string, error) {
	raw, err := runWorktreeGit(ctx, repoRoot, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	if err != nil {
		if gitExitOne(err) {
			return "", "", nil
		}
		return "", "", worktreeError("worktree_base_unresolved", "cannot resolve local origin/HEAD: %v", err)
	}
	ref := strings.TrimSpace(string(raw))
	if ref == "" || !utf8.ValidString(ref) || !strings.HasPrefix(ref, "refs/remotes/origin/") {
		return "", "", nil
	}
	commit, ok, resolveErr := resolveLocalCommit(ctx, repoRoot, ref)
	if resolveErr != nil || !ok {
		return "", "", resolveErr
	}
	return ref, commit, nil
}

func resolveLocalCommit(ctx context.Context, repoRoot, ref string) (string, bool, error) {
	raw, err := runWorktreeGit(ctx, repoRoot, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		if gitExitOne(err) {
			return "", false, nil
		}
		return "", false, worktreeError("worktree_base_unresolved", "cannot resolve %s: %v", ref, err)
	}
	commit := strings.TrimSpace(string(raw))
	if !validWorktreeCommit(commit) {
		return "", false, nil
	}
	return commit, true, nil
}

func commitReachableFrom(ctx context.Context, repoRoot, commit, baseCommit string) (bool, error) {
	_, err := runWorktreeGit(ctx, repoRoot, "merge-base", "--is-ancestor", commit, baseCommit)
	if err == nil {
		return true, nil
	}
	if gitExitOne(err) {
		return false, nil
	}
	return false, worktreeError("worktree_identity_unreadable", "cannot check reachability of %s from %s: %v", commit, baseCommit, err)
}
