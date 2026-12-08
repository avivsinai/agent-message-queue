package team

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type gitRunner func(context.Context, ...string) (string, error)

func repoFacts(ctx context.Context, git gitRunner, path string) (string, string, error) {
	if path == "" {
		return "", "", errors.New("repo is required")
	}
	top, err := gitOutput(ctx, git, "-C", path, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", err
	}
	common, err := gitOutput(ctx, git, "-C", top, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", "", err
	}
	if common != filepath.Join(top, ".git") {
		return "", "", fmt.Errorf("repo must be the main checkout, not linked worktree %s", top)
	}
	for _, candidate := range []string{"origin/HEAD", "main", "master"} {
		if candidate == "origin/HEAD" {
			if ref, err := gitOutput(ctx, git, "-C", top, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
				return top, ref, nil
			}
			continue
		}
		if _, err := git(ctx, "-C", top, "show-ref", "--verify", "--quiet", "refs/heads/"+candidate); err == nil {
			return top, candidate, nil
		}
	}
	return "", "", fmt.Errorf("repo %s has no origin/HEAD, main, or master ref", top)
}

func ensureWorktree(ctx context.Context, git gitRunner, repo, path, ref string) error {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("worktree path already exists: %s", path)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if _, err := git(ctx, "-C", repo, "worktree", "add", "--detach", path, ref); err != nil {
		return fmt.Errorf("create worktree %s: %w", path, err)
	}
	return nil
}

func gitOutput(ctx context.Context, git gitRunner, args ...string) (string, error) {
	output, err := git(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(output))
	}
	return strings.TrimSpace(output), nil
}
