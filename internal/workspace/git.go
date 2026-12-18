// Package workspace queries and manages Git worktrees for callers that own
// the workspace policy.
package workspace

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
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

func runGitDiagnostic(ctx context.Context, cwd string, mode gitConfigMode, args ...string) ([]byte, error) {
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
	// The filter-config probe and the diagnostic command are two Git
	// spawns. One shared budget made the second spawn the load hostage of
	// the first on a busy runner, killing it mid-read and typing a timeout
	// as unreadable repository state. Each spawn gets its own budget; a
	// caller's cancellation still bounds both.
	probeCtx, probeCancel := context.WithTimeout(ctx, gitDiagnosticTimeout)
	overrides, err := worktreeFilterOverrides(probeCtx, root)
	probeCancel()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, gitDiagnosticTimeout)
	defer cancel()
	return runWorktreeGitWithOverrides(ctx, root, mode, false, overrides, append([]string{"-C", dir}, args...)...)
}
