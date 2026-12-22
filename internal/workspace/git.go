// Package workspace queries and manages Git worktrees for callers that own
// the workspace policy.
package workspace

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/route"
)

const gitDiagnosticTimeout = 2 * time.Second

// TopLevel returns the worktree root reported by Git.
func TopLevel(cwd string) (string, error) {
	output, err := runGitDiagnostic(context.Background(), cwd, gitWorkspaceConfig, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	top := strings.TrimSuffix(string(output), "\n")
	if top == "" {
		return "", fmt.Errorf("git returned an empty worktree root")
	}
	return top, nil
}

// List returns the worktree paths registered with the repository.
func List(cwd string) ([]string, error) {
	output, err := runGitDiagnostic(context.Background(), cwd, gitWorkspaceConfig, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var worktrees []string
	for _, field := range bytes.Split(output, []byte{0}) {
		const prefix = "worktree "
		if !bytes.HasPrefix(field, []byte(prefix)) {
			continue
		}
		path := string(field[len(prefix):])
		if path != "" {
			worktrees = append(worktrees, path)
		}
	}
	return worktrees, nil
}

type gitFilterCacheKey struct{}

type gitFilterCache struct {
	mu      sync.Mutex
	filters map[string][]string
}

// WithGitFilterCache scopes worktree filter discovery for metadata Git calls
// to one command context. A later command gets a fresh context so it observes
// updated user and repository configuration.
func WithGitFilterCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, gitFilterCacheKey{}, &gitFilterCache{
		filters: make(map[string][]string),
	})
}

// WorktreeFilterOverridesForArgs returns neutralized Git config overrides for
// dir, reusing cached metadata discovery when ctx carries a filter cache.
func WorktreeFilterOverridesForArgs(ctx context.Context, dir string, args []string) ([]string, error) {
	c, _ := ctx.Value(gitFilterCacheKey{}).(*gitFilterCache)
	if c == nil || len(args) == 0 {
		return worktreeFilterOverrides(ctx, dir)
	}
	// Only reuse discovery for metadata commands. Commands that can convert
	// files (including status) must see current branch and worktree filters,
	// even if a checkout is replaced during the command.
	switch args[0] {
	case "rev-parse", "config", "ls-files", "ls-tree", "for-each-ref", "symbolic-ref", "check-ref-format", "check-attr",
		"write-tree", "update-ref", "bundle", "log", "cat-file":
	case "stash", "worktree":
		if len(args) < 2 || args[1] != "list" {
			return worktreeFilterOverrides(ctx, dir)
		}
	default:
		return worktreeFilterOverrides(ctx, dir)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if overrides, ok := c.filters[dir]; ok {
		return overrides, nil
	}
	overrides, err := worktreeFilterOverrides(ctx, dir)
	if err == nil {
		c.filters[dir] = overrides
	}
	return overrides, err
}

// GitCommand builds a context-bound Git subprocess invocation. All literal
// Git command construction stays inside package workspace.
func GitCommand(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "git", args...)
}

func runGitDiagnostic(ctx context.Context, cwd string, mode gitConfigMode, args ...string) ([]byte, error) {
	return runGitWithBudget(ctx, cwd, mode, gitDiagnosticTimeout, args...)
}

func runGitWithBudget(ctx context.Context, cwd string, mode gitConfigMode, budget time.Duration, args ...string) ([]byte, error) {
	dir, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	// Guard the whole checkout. The separator preserves trailing spaces in
	// directory names when the route walker trims its input.
	root, ok := (route.Walker{}).GitBoundary(dir + string(filepath.Separator))
	if !ok {
		root = dir
	}
	// Diagnostic probes get their own short budget so a slow config probe does
	// not starve the command; callers with budget == 0 keep their deadline, or
	// fall back to the default diagnostic limit when no deadline is set.
	if budget <= 0 {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			budget = gitDiagnosticTimeout
		}
	}
	probeCtx := ctx
	if budget > 0 {
		var probeCancel context.CancelFunc
		probeCtx, probeCancel = context.WithTimeout(ctx, budget)
		defer probeCancel()
	}
	overrides, err := worktreeFilterOverrides(probeCtx, root)
	if err != nil {
		return nil, err
	}
	cmdCtx := ctx
	if budget > 0 {
		var cancel context.CancelFunc
		cmdCtx, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
	}
	return runWorktreeGitWithOverrides(cmdCtx, root, mode, false, overrides, append([]string{"-C", dir}, args...)...)
}
