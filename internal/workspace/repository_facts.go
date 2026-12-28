package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// OriginURL returns the configured URL of the origin remote in cwd using the
// workspace Git config (ignoring global/system insteadOf rewrites), matching
// SyncMerged and honoring the caller's context deadline.
func OriginURL(ctx context.Context, cwd string) (string, error) {
	data, err := runGitWithBudget(ctx, cwd, gitWorkspaceConfig, 0, "remote", "get-url", "origin")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// PushTarget is the remote and branch selected by @{push}.
type PushTarget struct {
	Remote string `json:"remote,omitempty"`
	Branch string `json:"branch,omitempty"`
}

// RepositoryFacts is a read-only snapshot. Empty values mean the corresponding
// Git fact was unavailable; they are never ownership or default-branch claims.
type RepositoryFacts struct {
	Worktree            string              `json:"worktree,omitempty"`
	CommonDir           string              `json:"common_dir,omitempty"`
	GitIdentityResolved bool                `json:"git_identity_resolved,omitempty"`
	NotGitRepository    bool                `json:"not_git_repository,omitempty"`
	Remotes             map[string]string   `json:"remotes,omitempty"`
	PushRemotes         map[string][]string `json:"push_remotes,omitempty"`
	DefaultBranches     map[string]string   `json:"default_branches,omitempty"`
	RemotePushRefs      map[string]bool     `json:"remote_push_refs,omitempty"`
	PushTarget          PushTarget          `json:"push_target,omitempty"`
	CurrentBranch       string              `json:"current_branch,omitempty"`
	Tags                map[string]bool     `json:"tags,omitempty"`
	TagsComplete        bool                `json:"tags_complete,omitempty"`
	// ProbeTimedOut means Git did not answer the first probe in time, so
	// discovery stopped there and every other fact is unread.
	ProbeTimedOut bool `json:"probe_timed_out,omitempty"`
}

// repositoryProbeTimeout bounds each Git run of the first discovery probe. It
// reads no objects, so Git that needs longer is hung, and later probes would
// only spend the rest of the caller's deadline.
const repositoryProbeTimeout = time.Second

// DiscoverRepository reads local Git facts without network operations. It
// preserves the effective user routing config, including global pushInsteadOf
// rules, while using the workspace's bounded, checked-executable Git runner.
// A shorter caller deadline takes precedence over the default five seconds.
// If Git does not answer the first probe, no other probe starts.
// Remote names are provided by %(push:remotename), so a slash in a remote
// name cannot be mistaken for part of the destination branch.
func DiscoverRepository(ctx context.Context, cwd string) (RepositoryFacts, error) {
	facts := RepositoryFacts{
		Worktree: cwd, Remotes: map[string]string{}, PushRemotes: map[string][]string{},
		DefaultBranches: map[string]string{}, RemotePushRefs: map[string]bool{}, Tags: map[string]bool{},
	}
	if cwd == "" || !filepath.IsAbs(cwd) {
		return facts, errors.New("workspace fact discovery requires an absolute working directory")
	}
	if ctx == nil {
		return facts, errors.New("workspace fact discovery requires a context")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	identityData, identityErr := runGitWithBudget(ctx, cwd, gitPushRoutingConfig, repositoryProbeTimeout, "rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel")
	if errors.Is(identityErr, context.DeadlineExceeded) {
		facts.ProbeTimedOut = true
		return facts, nil
	}
	identity := strings.TrimSuffix(string(identityData), "\n")
	if lines := strings.Split(identity, "\n"); identityErr == nil && len(lines) == 2 && filepath.IsAbs(lines[0]) && filepath.IsAbs(lines[1]) {
		facts.CommonDir, facts.Worktree = lines[0], lines[1]
		facts.GitIdentityResolved = true
	} else if gitNotRepository(cwd, identityErr) {
		facts.NotGitRepository = true
	} else if bare, bareErr := gitText(ctx, cwd, "rev-parse", "--is-bare-repository"); bareErr == nil && bare == "true" {
		if common, commonErr := gitIdentityText(ctx, cwd, "rev-parse", "--path-format=absolute", "--git-common-dir"); commonErr == nil && filepath.IsAbs(common) {
			facts.CommonDir = common
			facts.GitIdentityResolved = true
		}
	}
	// Cap the number of local Git invocations in a repository with many
	// remotes. An omitted remote remains unverified and asks if it is used.
	const maxRemotes = 64
	if names, err := gitText(ctx, cwd, "remote"); err == nil && names != "" {
		for index, name := range strings.Split(names, "\n") {
			if index == maxRemotes || name == "" {
				break
			}
			if url, err := gitText(ctx, cwd, "remote", "get-url", "--", name); err == nil && url != "" {
				facts.Remotes[name] = url
			}
			if urls, err := gitText(ctx, cwd, "remote", "get-url", "--push", "--all", "--", name); err == nil {
				urls = strings.TrimSpace(urls)
				if urls != "" {
					facts.PushRemotes[name] = strings.Split(urls, "\n")
				}
			}
			prefix := "refs/remotes/" + name + "/"
			if head, err := gitText(ctx, cwd, "symbolic-ref", "--quiet", prefix+"HEAD"); err == nil && strings.HasPrefix(head, prefix) && len(head) > len(prefix) {
				facts.DefaultBranches[name] = strings.TrimPrefix(head, prefix)
			}
			// Exit 1 means the optional key is absent. A different error
			// leaves its presence uncertain and must retain fail-closed policy.
			if refs, err := gitText(ctx, cwd, "config", "--get-all", "remote."+name+".push"); err == nil {
				facts.RemotePushRefs[name] = strings.TrimSpace(refs) != ""
			} else {
				var exitErr *exec.ExitError
				facts.RemotePushRefs[name] = !errors.As(err, &exitErr) || exitErr.ExitCode() != 1
			}
		}
	}
	facts.CurrentBranch, _ = gitText(ctx, cwd, "branch", "--show-current")
	if facts.CurrentBranch != "" {
		// Unlike rev-parse of @{push}, %(push) describes a first push even
		// when no local remote-tracking ref exists yet.
		line, err := gitText(ctx, cwd, "for-each-ref", "--format=%(push:remotename)%00%(push)", "refs/heads/"+facts.CurrentBranch)
		remote, target, found := strings.Cut(line, "\x00")
		if err == nil && found && strings.HasPrefix(target, "refs/remotes/"+remote+"/") && len(target) > len("refs/remotes/"+remote+"/") {
			facts.PushTarget = PushTarget{Remote: remote, Branch: strings.TrimPrefix(target, "refs/remotes/"+remote+"/")}
		}
	}
	tags, err := gitText(ctx, cwd, "for-each-ref", "--format=%(refname:strip=2)", "refs/tags")
	if err == nil {
		tags = strings.TrimSpace(tags)
		facts.TagsComplete = strings.Count(tags, "\n") < 4096
		for index, tag := range strings.Split(tags, "\n") {
			if index == 4096 || tag == "" {
				break
			}
			facts.Tags[tag] = true
		}
	}
	return facts, nil
}

// RegisteredWorktreeFacts is one immutable view of Git's worktree registry.
// BranchWorktrees contains claims from other worktrees only.
type RegisteredWorktreeFacts struct {
	Primary         string
	Worktrees       []string
	BranchWorktrees map[string][]string
}

// DiscoverRegisteredWorktreeFacts reads the registry once for all gate facts.
func DiscoverRegisteredWorktreeFacts(ctx context.Context, currentWorktree string) (RegisteredWorktreeFacts, error) {
	records, err := worktreeRegistry(ctx, currentWorktree)
	if err != nil {
		return RegisteredWorktreeFacts{}, err
	}
	if len(records) == 0 || records[0].Path == "" {
		return RegisteredWorktreeFacts{}, fmt.Errorf("worktree_identity_unreadable: primary checkout is absent")
	}
	facts := RegisteredWorktreeFacts{
		Primary: canonicalAuditPath(records[0].Path), Worktrees: []string{}, BranchWorktrees: map[string][]string{},
	}
	current := canonicalAuditPath(currentWorktree)
	for _, record := range records {
		if record.Path == "" {
			continue
		}
		path := canonicalAuditPath(record.Path)
		facts.Worktrees = append(facts.Worktrees, path)
		branch, ok := strings.CutPrefix(record.Branch, "refs/heads/")
		if !ok || branch == "" || path == current {
			continue
		}
		facts.BranchWorktrees[branch] = append(facts.BranchWorktrees[branch], path)
	}
	for _, paths := range facts.BranchWorktrees {
		sort.Strings(paths)
	}
	return facts, nil
}

// DiscoverBranchWorktrees returns other worktrees' checked-out branches.
// The caller decides when this extra Git read is needed. A read failure returns
// no claims; the false completeness bit makes the gate ask instead of allowing.
func DiscoverBranchWorktrees(ctx context.Context, currentWorktree string) (map[string][]string, bool) {
	facts, err := DiscoverRegisteredWorktreeFacts(ctx, currentWorktree)
	if err != nil {
		return nil, false
	}
	return facts.BranchWorktrees, true
}

func gitNotRepository(cwd string, err error) bool {
	var commandErr *worktreeGitCommandError
	if !errors.As(err, &commandErr) || !strings.HasPrefix(commandErr.stderr, "fatal: not a git repository") {
		return false
	}
	// A .git file or directory means Git metadata exists but is broken. That
	// is not confirmation of a non-Git project, so learning gets no identity.
	for dir := filepath.Clean(cwd); ; dir = filepath.Dir(dir) {
		if _, statErr := os.Lstat(filepath.Join(dir, ".git")); statErr == nil {
			return false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return true
		}
	}
}

func gitIdentityText(ctx context.Context, cwd string, args ...string) (string, error) {
	data, err := runGitDiagnostic(ctx, cwd, gitPushRoutingConfig, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(data), "\n"), nil
}

func gitText(ctx context.Context, cwd string, args ...string) (string, error) {
	data, err := runGitDiagnostic(ctx, cwd, gitPushRoutingConfig, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}
