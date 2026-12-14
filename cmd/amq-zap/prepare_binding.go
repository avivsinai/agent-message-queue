package main

import (
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

type boundWorktreeArtifact struct {
	Artifact  zaptx.Artifact
	RepoRoot  string
	CommonDir string
	Entries   []workspaceBinding
}

type workspaceBinding struct {
	EntryID string
	Path    string
	Target  string
}

// bindWorktreeDestinations resolves only destination-local committed scope.
// Repository and entry IDs authorize manifest selection; the declared portable
// path authorizes the target. Neither artifact order nor Entry.Path is used.
func bindWorktreeDestinations(workspace string, scope planScope, artifacts []zaptx.Artifact) ([]boundWorktreeArtifact, error) {
	byRepo := make(map[string]planRepository, len(scope.Repositories))
	for _, repo := range scope.Repositories {
		byRepo[repo.ID] = repo
	}
	seen := make(map[string]bool, len(scope.Repositories))
	bound := make([]boundWorktreeArtifact, 0, len(artifacts))
	for _, artifact := range artifacts {
		repo, ok := byRepo[artifact.RepoID]
		if !ok {
			return nil, fmt.Errorf("UNSUPPORTED_LAYOUT: repository %q is not declared in the destination scope; edit .amq/zap.json to declare its local anchor and worktrees, then git add -- .amq/zap.json and git commit -m \"Declare transfer scope\" -- .amq/zap.json", artifact.RepoID)
		}
		if seen[artifact.RepoID] || len(artifact.Worktrees) != len(repo.Worktrees) {
			return nil, fmt.Errorf("UNSUPPORTED_LAYOUT: repository %q does not bijectively cover its destination scope", artifact.RepoID)
		}
		seen[artifact.RepoID] = true
		byPath := make(map[string]string, len(repo.Worktrees))
		for _, path := range repo.Worktrees {
			byPath[path] = path
		}
		result := boundWorktreeArtifact{Artifact: artifact, Entries: make([]workspaceBinding, 0, len(artifact.Worktrees))}
		for _, binding := range artifact.Worktrees {
			path, ok := byPath[binding.Path]
			if !ok {
				return nil, fmt.Errorf("UNSUPPORTED_LAYOUT: repository %q path %q is not declared in the destination scope", artifact.RepoID, binding.Path)
			}
			delete(byPath, binding.Path)
			result.Entries = append(result.Entries, workspaceBinding{EntryID: binding.EntryID, Path: path, Target: filepath.Join(workspace, filepath.FromSlash(path))})
		}
		if len(byPath) != 0 {
			return nil, fmt.Errorf("UNSUPPORTED_LAYOUT: repository %q omits destination scope worktrees", artifact.RepoID)
		}
		// CommonDir is resolved separately from the local anchor or parked worktrees.
		bound = append(bound, result)
	}
	if len(seen) != len(scope.Repositories) {
		return nil, fmt.Errorf("UNSUPPORTED_LAYOUT: worktree artifacts do not cover every destination scope repository")
	}
	return bound, nil
}
