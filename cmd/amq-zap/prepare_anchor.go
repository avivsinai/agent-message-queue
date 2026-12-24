package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
)

// resolveRepositoryAnchor proves the local repository common dir from the
// destination scope, never from an incoming source path or entry order.
func resolveRepositoryAnchor(ctx context.Context, root string, repo planRepository) (checkout, commonDir string, err error) {
	var candidates []string
	if repo.Anchor != "" {
		candidates = append(candidates, filepath.Join(root, filepath.FromSlash(repo.Anchor)))
	}
	for _, path := range repo.Worktrees {
		candidate := filepath.Join(root, filepath.FromSlash(path))
		if info, err := os.Lstat(candidate); err == nil && info.IsDir() {
			candidates = append(candidates, candidate)
		} else if err != nil && !os.IsNotExist(err) {
			return "", "", err
		}
	}
	if len(candidates) == 0 {
		return "", "", fmt.Errorf("UNSUPPORTED_LAYOUT: repo %s has no local checkout; set repositories[%s].anchor in <scope file>", repo.ID, repo.ID)
	}
	common := ""
	for _, candidate := range candidates {
		resolved, err := zapworktree.ZapGitCommonDir(ctx, candidate)
		if err != nil {
			if repo.Anchor != "" && candidate == candidates[0] {
				return "", "", fmt.Errorf("UNSUPPORTED_LAYOUT: repo %s anchor is not a Git checkout: %v", repo.ID, err)
			}
			continue
		}
		if common == "" {
			common = resolved
			checkout = candidate
		} else if common != resolved {
			return "", "", errors.New("UNSUPPORTED_LAYOUT: repository anchor and selected worktrees resolve to different common dirs")
		}
	}
	if common == "" {
		return "", "", fmt.Errorf("UNSUPPORTED_LAYOUT: repo %s has no usable local checkout; set repositories[%s].anchor in <scope file>", repo.ID, repo.ID)
	}
	return checkout, common, nil
}

// worktreeStageRoot is where preparation stages the worktrees of one
// transaction, inside the common dir of their repository.
func worktreeStageRoot(commonDir, tx string) string {
	return filepath.Join(commonDir, "amq-zap-stage-"+tx)
}

func byRepoID(scope planScope, id string) planRepository {
	for _, repo := range scope.Repositories {
		if repo.ID == id {
			return repo
		}
	}
	return planRepository{ID: id}
}

func pathRelative(root, target string) string {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return ""
	}
	return filepath.ToSlash(rel)
}
