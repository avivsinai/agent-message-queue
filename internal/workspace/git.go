// Package workspace queries and manages Git worktrees for callers that own
// the workspace policy.
package workspace

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const gitDiagnosticTimeout = 2 * time.Second

// TopLevel returns the worktree root reported by Git.
func TopLevel(cwd string) (string, error) {
	output, err := runGitDiagnostic(cwd, "rev-parse", "--show-toplevel")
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
	output, err := runGitDiagnostic(cwd, "worktree", "list", "--porcelain", "-z")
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

func runGitDiagnostic(cwd string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitDiagnosticTimeout)
	defer cancel()
	cmdArgs := append([]string{"-C", cwd}, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	cmd.Env = gitDiagnosticEnv()
	return cmd.Output()
}

func gitDiagnosticEnv() []string {
	blocked := map[string]struct{}{
		"GIT_COMMON_DIR": {},
		"GIT_DIR":        {},
		"GIT_WORK_TREE":  {},
	}
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if _, skip := blocked[key]; !skip {
			env = append(env, entry)
		}
	}
	return env
}
