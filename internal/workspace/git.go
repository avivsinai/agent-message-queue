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
	top := strings.TrimSpace(string(output))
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
		path := strings.TrimSpace(string(field[len(prefix):]))
		if path != "" {
			worktrees = append(worktrees, path)
		}
	}
	return worktrees, nil
}

func runGitDiagnostic(ctx context.Context, cwd string, mode gitConfigMode, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitDiagnosticTimeout)
	defer cancel()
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
	return runWorktreeGitWithCancellation(ctx, root, mode, false, append([]string{"-C", dir}, args...)...)
}
