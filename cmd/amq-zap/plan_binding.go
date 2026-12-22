package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
)

// Git enumerates registered worktrees independently of the selected scope
// order. Join by the export identity and transmit only portable scope paths.
func (repo planRepository) bindExport(dir, name string, exported *zapworktree.ZapWorktreeManifest) (zaptx.Artifact, error) {
	paths := make(map[string]string, len(repo.Worktrees))
	for _, path := range repo.Worktrees {
		id := zapworktree.ZapWorktreeID(filepath.Join(dir, filepath.FromSlash(path)))
		paths[id] = path
	}
	mismatch := fmt.Errorf("UNSUPPORTED_LAYOUT: export does not match worktrees for repository %q", repo.ID)
	if len(paths) != len(repo.Worktrees) || len(paths) != len(exported.Worktrees) {
		return zaptx.Artifact{}, mismatch
	}
	a := zaptx.Artifact{Name: name, RepoID: repo.ID}
	for _, entry := range exported.Worktrees {
		path, ok := paths[entry.ID]
		if !ok {
			return zaptx.Artifact{}, mismatch
		}
		delete(paths, entry.ID)
		a.Worktrees = append(a.Worktrees, zaptx.WorktreeBinding{EntryID: entry.ID, Path: path})
	}
	slices.SortFunc(a.Worktrees, func(a, b zaptx.WorktreeBinding) int { return strings.Compare(a.Path, b.Path) })
	return a, nil
}
