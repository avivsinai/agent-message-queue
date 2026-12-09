package workspace

import (
	"context"
	"fmt"
	"strings"
)

// SyncMerged advances the primary checkout to the fetched default branch only if
// that branch contains the verified merge and can fast-forward the clean checkout.
func SyncMerged(ctx context.Context, cwd, origin, branch, commit string) error {
	trees, err := List(cwd)
	if err != nil {
		return err
	}
	if len(trees) == 0 {
		return fmt.Errorf("no shared checkout")
	}
	root := trees[0]
	git := func(args ...string) (string, error) {
		out, err := runWorktreeGit(ctx, root, args...)
		return strings.TrimSuffix(string(out), "\n"), err
	}
	check := func() error {
		remote, err := git("remote", "get-url", "origin")
		if err != nil {
			return err
		}
		if remote != origin {
			return fmt.Errorf("shared checkout origin differs from the verified repository")
		}
		current, err := git("symbolic-ref", "HEAD")
		if err != nil {
			return err
		}
		if current != "refs/heads/"+branch {
			return fmt.Errorf("shared checkout is not on %s", branch)
		}
		status, err := git("status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none")
		if err != nil {
			return err
		}
		if status != "" {
			return fmt.Errorf("shared checkout is dirty: %s", root)
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	ref := "refs/heads/" + branch
	if _, err := git("check-ref-format", ref); err != nil {
		return err
	}
	if _, err := git("fetch", "--no-tags", "--no-recurse-submodules", "origin", ref+":refs/remotes/origin/"+branch); err != nil {
		return err
	}
	target, err := git("rev-parse", "--verify", "refs/remotes/origin/"+branch+"^{commit}")
	if err != nil {
		return err
	}
	if _, err := git("merge-base", "--is-ancestor", commit, target); err != nil {
		return fmt.Errorf("fetched default branch does not contain merge %s: %w", commit, err)
	}
	if err := check(); err != nil {
		return err
	}
	if _, err := git("merge-base", "--is-ancestor", "HEAD", target); err != nil {
		return fmt.Errorf("shared checkout cannot fast-forward: %w", err)
	}
	_, err = git("-c", "merge.autostash=false", "merge", "--ff-only", "--no-autostash", "--", target)
	return err
}
