package zapworktree

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// VerifyZapScope compares the bytes read through the workspace directory
// handle with the committed declaration. Hashing without -w stores nothing.
func VerifyZapScope(ctx context.Context, dir string, data []byte) error {
	head, err := runZapGit(ctx, dir, "rev-parse", "--verify", "HEAD:./.amq/zap.json")
	if err != nil {
		return zapRefuse("INVALID_SCOPE", "commit .amq/zap.json in the workspace")
	}
	actual, err := runZapGitStdin(ctx, dir, nil, data, "hash-object", "--stdin")
	if err != nil || actual.String() != head.String() {
		return zapRefuse("INVALID_SCOPE", ".amq/zap.json must match the workspace commit")
	}
	return nil
}

// ZapCheckTransferSource requires a linked checkout with a matching Git
// backlink. A separate Git directory alone does not make a checkout movable.
// It names an AMQ root by its declared path, which also the other host can read.
func ZapCheckTransferSource(ctx context.Context, path, declared, repoID string) error {
	admin, err := workspace.WorktreeGitIdentity(ctx, path)
	if err != nil {
		return zapRefuse("WORKTREE_UNREADABLE", "cannot identify %s: %v", declared, err)
	}
	if !workspace.SameWorktreePath(admin.TopLevel, path) {
		return zapRefuse("NOT_A_WORKTREE", "%s is not a checkout root", declared)
	}
	if workspace.SameWorktreePath(admin.GitDir, admin.CommonDir) {
		return zapRefuse("UNSUPPORTED_LAYOUT", "%s is the main checkout of %s; zap moves linked worktrees only", declared, repoID)
	}
	if err := workspace.VerifyLinkedWorktreeIdentity(path, admin); err != nil {
		return zapRefuse("NOT_A_WORKTREE", "cannot verify linked checkout %s: %v", declared, err)
	}
	if zapIsAMQRoot(path) {
		return zapRefuse("MEMBERSHIP", "worktree %q is an AMQ root, and a queue does not move as a worktree: remove %q from \"worktrees\" in .amq/zap.json and commit the file, or move the queue out of that worktree", declared, declared)
	}
	return nil
}

// ZapWorktreePlan is a read-only observation, not a snapshot for export.
type ZapWorktreePlan struct {
	Ignored []string `json:"ignored,omitempty"`
	Path    string   `json:"path"`
	Head    string   `json:"head"`
	Branch  string   `json:"branch,omitempty"`
	Changed int      `json:"changed"`
}

// ZapPlanWorktrees checks the same selection and unsafe states as export.
// The Git runner disables optional locks and lazy fetching. No index copy,
// temporary ref, tree object or bundle is needed to inspect a worktree.
func ZapPlanWorktrees(ctx context.Context, repo string, selected []string) ([]ZapWorktreePlan, error) {
	if len(selected) == 0 {
		return nil, zapRefuse("NO_WORKTREES", "declare at least one worktree")
	}
	_, paths, err := zapResolveSelection(ctx, repo, selected)
	if err != nil {
		return nil, err
	}
	if len(paths) != len(selected) {
		return nil, zapRefuse("NOT_A_WORKTREE", "selection no longer matches registered worktrees")
	}
	var heads []string
	plans := make([]ZapWorktreePlan, 0, len(paths))
	for _, path := range paths {
		if err := zapRefuseAMQRootWorktree(path); err != nil {
			return nil, err
		}
		if err := zapRefuseUnsafeState(ctx, path); err != nil {
			return nil, err
		}
		out, err := runZapGit(ctx, path, "status", "--porcelain=v2", "--branch", "--no-ahead-behind", "--no-renames", "--untracked-files=all", "-z")
		if err != nil {
			return nil, zapRefuse("STATUS_FAILED", "cannot inspect %s: %v", path, err)
		}
		p := ZapWorktreePlan{Path: path}
		for line := range strings.SplitSeq(out.String(), "\x00") {
			switch {
			case strings.HasPrefix(line, "# branch.oid "):
				p.Head = strings.TrimPrefix(line, "# branch.oid ")
			case strings.HasPrefix(line, "# branch.head "):
				p.Branch = strings.TrimPrefix(line, "# branch.head ")
				if p.Branch == "(detached)" {
					p.Branch = ""
				}
			case strings.HasPrefix(line, "u "):
				return nil, zapRefuse("INDEX_UNMERGED", "%s has unmerged entries", path)
			case strings.HasPrefix(line, "1 "), strings.HasPrefix(line, "? "):
				p.Changed++
			}
		}
		if p.Head == "" || p.Head == "(initial)" {
			return nil, zapRefuse("UNBORN_HEAD", "%s has no commits yet", path)
		}
		names, err := runZapGit(ctx, path, "ls-files", "--cached", "--others", "--exclude-standard", "-z")
		if err != nil {
			return nil, zapRefuse("INDEX_UNREADABLE", "cannot list selected files for %s", path)
		}
		indexed, err := runZapGit(ctx, path, "ls-files", "--cached", "-z")
		if err != nil {
			return nil, zapRefuse("INDEX_UNREADABLE", "cannot list tracked files for %s", path)
		}
		committed, err := runZapGit(ctx, path, "ls-tree", "-r", "-z", "--name-only", "HEAD")
		if err != nil {
			return nil, zapRefuse("INDEX_UNREADABLE", "cannot list committed files for %s", path)
		}
		tracked := map[string]bool{}
		for _, names := range []string{indexed.String(), committed.String()} {
			for name := range strings.SplitSeq(names, "\x00") {
				tracked[name] = true
			}
		}
		amqRoots := zapFindAMQRoots(path)
		var selectedNames []string
		for name := range strings.SplitSeq(names.String(), "\x00") {
			// Git carries every tracked name in its index and history, also one
			// whose working file stays behind.
			stays := zapMembershipExcluded(name, tracked[name]) || zapUnderAMQRoot(name, amqRoots)
			if name == "" || stays && !tracked[name] {
				continue
			}
			if err := zapRefuseSecretPath(name); err != nil {
				return nil, err
			}
			if stays {
				continue
			}
			selectedNames = append(selectedNames, name)
		}
		if err := zapRefusePathFilters(ctx, path, selectedNames); err != nil {
			return nil, err
		}
		p.Ignored, err = zapIgnoredPaths(ctx, path)
		if err != nil {
			return nil, err
		}
		heads = append(heads, p.Head)
		plans = append(plans, p)
	}
	if err := zapRefuseSecrets(ctx, repo, heads, nil); err != nil {
		return nil, err
	}
	return plans, nil
}

// ZapTrackerRemoteReachable performs the read-only Git transport probe for
// a validated tracker URL. It never writes repository state or returns the
// remote's diagnostic output.
func ZapTrackerRemoteReachable(ctx context.Context, address string) bool {
	cmd := workspace.GitCommand(ctx, "ls-remote", "--", address, "HEAD")
	cmd.Dir = string(filepath.Separator)
	cmd.Env = append(workspace.StableGitEnvironment(os.Environ()), "GIT_ALLOW_PROTOCOL=ssh:https",
		"GIT_SSH_COMMAND=ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o UpdateHostKeys=no")
	cmd.WaitDelay = time.Second
	return cmd.Run() == nil
}
