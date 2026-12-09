package launch

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// WorktreeDeclaration asks for one existing or new worktree below the project
// checkout. Base applies only when the path is created; a registered worktree
// keeps its own branch, commits and uncommitted work when it is reused.
type WorktreeDeclaration struct {
	Path string `json:"path"`
	Base string `json:"base,omitempty"`
}

type WorktreeAction string

const (
	WorktreeCreate WorktreeAction = "create"
	WorktreeReuse  WorktreeAction = "reuse"
)

// WorktreeFacts are observations, not authorization. They are deliberately
// outside SemanticDigest: a branch, commit, dirty file or exclude edit must
// not make a declared worktree lose its launch trust.
type WorktreeFacts struct {
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
	Dirty  bool   `json:"dirty"`
}

// WorktreePlan describes the mutation, if any, authorized by the plan. The
// prepared base commit does not authorize replacing an existing worktree.
type WorktreePlan struct {
	Path          string         `json:"path"`
	Action        WorktreeAction `json:"action"`
	BaseRef       string         `json:"base_ref,omitempty"`
	BaseCommit    string         `json:"base_commit,omitempty"`
	BaseCommitUTC time.Time      `json:"base_commit_time,omitzero"`
	// DeclaredBase is the optional base from the declaration, not its
	// resolved ref. It keeps session trust stable after create becomes reuse.
	DeclaredBase string         `json:"declared_base,omitempty"`
	GitIgnored   bool           `json:"git_ignored"`
	Facts        *WorktreeFacts `json:"facts,omitempty"`
}

// applyPlanWorktrees applies only planned worktrees, before any execution
// tickets, launch journal or seat process. Calls after an earlier partial
// attempt reuse the same registered path instead of cleaning or recreating it.
func applyPlanWorktrees(ctx context.Context, projectRoot string, cfg ProjectConfig, plan *Plan) error {
	declarations := make(map[string]*WorktreeDeclaration, len(cfg.Agents))
	for _, agent := range cfg.Agents {
		declarations[agent.Handle] = agent.Worktree
	}
	for i := range plan.Agents {
		agent := &plan.Agents[i]
		if agent.Worktree == nil {
			continue
		}
		declaration := declarations[agent.Handle]
		if declaration == nil {
			return worktreeError("worktree_state_changed", "agent %q has an unapproved worktree plan", agent.Handle)
		}
		applied, err := applyPreparedWorktree(ctx, projectRoot, declaration, *agent.Worktree)
		if err != nil {
			return fmt.Errorf("agent %q: %w", agent.Handle, err)
		}
		agent.Worktree = cloneWorktreePlan(&applied)
	}
	return nil
}

// WorktreeError carries a stable reason. Its detail is diagnostic only.
type WorktreeError struct {
	Code, Detail string
}

func (e *WorktreeError) Error() string {
	if e.Detail == "" {
		return e.Code
	}
	return e.Code + ": " + e.Detail
}

func worktreeError(code, format string, args ...any) error {
	return &WorktreeError{Code: code, Detail: fmt.Sprintf(format, args...)}
}

func worktreeCode(err error) string {
	var refusal *WorktreeError
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return ""
}

// Validate checks the declaration shape, not mutable repository state.
func (d *WorktreeDeclaration) Validate() error {
	_, err := validateWorktreeDeclaration(d)
	return err
}

func validateWorktreeDeclaration(declaration *WorktreeDeclaration) (string, error) {
	if declaration == nil {
		return "", nil
	}
	path := declaration.Path
	if !utf8.ValidString(path) || len(path) > 4096 || path == "" || path == "." || !filepath.IsLocal(path) || filepath.ToSlash(filepath.Clean(path)) != path {
		return "", worktreeError("worktree_outside_project", "path must be a clean local path below the project worktree")
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".git" {
			return "", worktreeError("worktree_outside_project", "the .git directory cannot be selected")
		}
	}
	if err := validateWorktreeBase(declaration.Base); err != nil {
		return "", err
	}
	return path, nil
}

func validateWorktreeBase(base string) error {
	if !utf8.ValidString(base) || len(base) > 256 || strings.HasPrefix(base, "-") {
		return worktreeError("worktree_base_invalid", "base must be a safe Git ref or commit")
	}
	for _, r := range base {
		if r <= 0x20 || r == 0x7f {
			return worktreeError("worktree_base_invalid", "base contains a control character or space")
		}
	}
	return nil
}

type cappedGitOutput struct {
	bytes.Buffer
	overflow bool
}

func (b *cappedGitOutput) Write(p []byte) (int, error) {
	remaining := 1<<20 - b.Len()
	if len(p) > remaining {
		_, _ = b.Write(p[:max(remaining, 0)])
		b.overflow = true
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

func runWorktreeGit(ctx context.Context, projectRoot string, args ...string) ([]byte, error) {
	return runWorktreeGitWithCancellation(ctx, projectRoot, false, args...)
}

func runWorktreeGitWithCancellation(ctx context.Context, projectRoot string, finishOnCancel bool, args ...string) ([]byte, error) {
	overrides, err := worktreeFilterOverrides(ctx, projectRoot)
	if err != nil {
		return nil, err
	}
	argv := []string{"-C", projectRoot,
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.fsmonitor=false",
		"-c", "core.untrackedCache=false",
		"-c", "log.showSignature=false",
	}
	argv = append(argv, overrides...)
	argv = append(argv, args...)
	return runNativeWorktreeGit(ctx, projectRoot, finishOnCancel, argv...)
}

func worktreeFilterOverrides(ctx context.Context, projectRoot string) ([]string, error) {
	// A config-local override is not catalog-driven and can name any driver.
	// Read effective config, then replace every discovered conversion
	// command. Local, worktree and included config are in scope, so clearing
	// global-config environment is not the only protection against a driver.
	raw, err := runNativeWorktreeGit(ctx, projectRoot, false,
		"-C", projectRoot, "config", "--includes", "--null", "--name-only",
		"--get-regexp", `^filter\..*\.(clean|smudge|process|required)$`)
	if worktreeCode(err) != "" {
		return nil, err
	}
	if err != nil && !gitExitOne(err) {
		return nil, worktreeError("worktree_identity_unreadable", "cannot inspect Git filter configuration: %v", err)
	}
	drivers := map[string]struct{}{}
	for _, key := range strings.Split(string(raw), "\x00") {
		if key == "" {
			continue
		}
		parts := strings.Split(key, ".")
		if len(parts) != 3 || parts[0] != "filter" || parts[1] == "" || len(parts[1]) > 256 {
			return nil, worktreeError("worktree_identity_unreadable", "Git returned an invalid filter driver name")
		}
		drivers[parts[1]] = struct{}{}
		if len(drivers) > 64 {
			return nil, worktreeError("worktree_identity_unreadable", "Git filter configuration exceeds 64 drivers")
		}
	}
	names := make([]string, 0, len(drivers))
	for driver := range drivers {
		names = append(names, driver)
	}
	slices.Sort(names)
	overrides := make([]string, 0, len(names)*6)
	for _, driver := range names {
		// cat copies the original bytes instead of interpreting the
		// repository's configured conversion commands.
		overrides = append(overrides,
			"-c", "filter."+driver+".clean=cat",
			"-c", "filter."+driver+".smudge=cat",
			"-c", "filter."+driver+".process=",
			"-c", "filter."+driver+".required=false",
		)
	}
	return overrides, nil
}

func runNativeWorktreeGit(ctx context.Context, projectRoot string, finishOnCancel bool, argv ...string) ([]byte, error) {
	// The registry and status are trusted inputs only after the native Git
	// executable passes the same containment guard as a provider.
	if err := ValidateExecutableContainment("git", projectRoot, "git"); err != nil {
		return nil, worktreeError("worktree_executable_contained", "git executable must be outside the project: %v", err)
	}
	cmd := exec.CommandContext(ctx, "git", argv...)
	if finishOnCancel {
		// A killed worktree add can leave locked initializing metadata and a
		// partial checkout. Let this already-authorized Git mutation finish;
		// subsequent read-only checks still honor the canceled context.
		cmd.Cancel = func() error { return nil }
	}
	// Stable diagnostic tokens support the typed offline-fetch refusal.
	cmd.Env = append(fsq.StableGitEnvironment(os.Environ()), "LC_ALL=C")
	var stdout, stderr cappedGitOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if stdout.overflow || stderr.overflow {
		return nil, worktreeError("worktree_identity_unreadable", "git output exceeds 1 MiB")
	}
	if err != nil {
		return nil, &worktreeGitCommandError{err: err, stderr: strings.TrimSpace(stderr.String())}
	}
	return stdout.Bytes(), nil
}

type worktreeGitCommandError struct {
	err    error
	stderr string
}

func (e *worktreeGitCommandError) Error() string {
	if e.stderr == "" {
		return e.err.Error()
	}
	return fmt.Sprintf("%v: %s", e.err, e.stderr)
}

func (e *worktreeGitCommandError) Unwrap() error { return e.err }

func gitNeedsFetch(err error) bool {
	var commandErr *worktreeGitCommandError
	if !errors.As(err, &commandErr) {
		return false
	}
	stderr := strings.ToLower(commandErr.stderr)
	return strings.Contains(stderr, "lazy fetch") && strings.Contains(stderr, "disabled")
}

func gitExitOne(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}

func canonicalWorktreePath(projectRoot, declared string) (string, string, error) {
	root, err := filepath.EvalSymlinks(projectRoot)
	if err != nil {
		return "", "", worktreeError("worktree_identity_unreadable", "cannot resolve the project worktree: %v", err)
	}
	candidate := filepath.Join(root, declared)
	if info, statErr := os.Lstat(candidate); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", "", worktreeError("worktree_path_symlink", "%q is a symlink; declare its real path and do not use the seat path as an alias", candidate)
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return "", "", worktreeError("worktree_identity_unreadable", "cannot inspect the seat path: %v", statErr)
	}
	current, rest := candidate, []string{}
	for {
		resolved, resolveErr := filepath.EvalSymlinks(current)
		if resolveErr == nil {
			for i := len(rest) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, rest[i])
			}
			candidate = resolved
			break
		}
		if !errors.Is(resolveErr, os.ErrNotExist) {
			return "", "", worktreeError("worktree_identity_unreadable", "cannot resolve worktree path: %v", resolveErr)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", "", worktreeError("worktree_identity_unreadable", "cannot resolve worktree parent")
		}
		rest = append(rest, filepath.Base(current))
		current = parent
	}
	rel, err := filepath.Rel(root, candidate)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", worktreeError("worktree_outside_project", "resolved path escapes the project worktree")
	}
	return root, candidate, nil
}

type gitWorktreeRecord struct {
	Path, Commit, Branch string
	Prunable             bool
	Locked               bool
	LockReason           string
}

func worktreeRegistry(ctx context.Context, projectRoot string) ([]gitWorktreeRecord, error) {
	raw, err := runWorktreeGit(ctx, projectRoot, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		if worktreeCode(err) != "" {
			return nil, err
		}
		return nil, worktreeError("worktree_identity_unreadable", "cannot list Git worktrees: %v", err)
	}
	var records []gitWorktreeRecord
	var current *gitWorktreeRecord
	for _, line := range strings.Split(string(raw), "\x00") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			records = append(records, gitWorktreeRecord{Path: strings.TrimPrefix(line, "worktree ")})
			current = &records[len(records)-1]
			if !utf8.ValidString(current.Path) {
				return nil, worktreeError("worktree_identity_unreadable", "worktree path is not UTF-8")
			}
		case current == nil:
			if line != "" {
				return nil, worktreeError("worktree_identity_unreadable", "unexpected Git worktree record")
			}
		case strings.HasPrefix(line, "HEAD "):
			current.Commit = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			current.Branch = strings.TrimPrefix(line, "branch ")
			if !utf8.ValidString(current.Branch) {
				return nil, worktreeError("worktree_identity_unreadable", "worktree branch is not UTF-8")
			}
		case line == "locked":
			current.Locked = true
		case strings.HasPrefix(line, "locked "):
			current.Locked = true
			current.LockReason = strings.TrimPrefix(line, "locked ")
		case strings.HasPrefix(line, "prunable"):
			current.Prunable = true
		}
	}
	if len(records) == 0 {
		return nil, worktreeError("worktree_identity_unreadable", "Git returned no worktree registry")
	}
	return records, nil
}

func registeredWorktree(records []gitWorktreeRecord, path string) (*gitWorktreeRecord, bool) {
	for i := range records {
		candidate := filepath.Clean(records[i].Path)
		if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
			candidate = resolved
		}
		if candidate == path {
			return &records[i], true
		}
	}
	return nil, false
}

func validWorktreeCommit(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func observeWorktree(ctx context.Context, record gitWorktreeRecord, path string) (WorktreeFacts, error) {
	commit, err := runWorktreeGit(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		return WorktreeFacts{}, worktreeError("worktree_identity_unreadable", "cannot identify worktree HEAD: %v", err)
	}
	value := strings.TrimSpace(string(commit))
	if !validWorktreeCommit(value) {
		return WorktreeFacts{}, worktreeError("worktree_identity_unreadable", "worktree HEAD is not a full commit")
	}
	status, err := runWorktreeGit(ctx, path, "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "--no-optional-locks", "status", "--ignore-submodules=all", "--porcelain", "--untracked-files=all")
	if err != nil {
		return WorktreeFacts{}, worktreeError("worktree_identity_unreadable", "cannot observe worktree status: %v", err)
	}
	return WorktreeFacts{Branch: record.Branch, Commit: value, Dirty: len(bytes.TrimSpace(status)) != 0}, nil
}

func worktreeIgnoreState(ctx context.Context, projectRoot, declared string) (bool, error) {
	_, err := runWorktreeGit(ctx, projectRoot, "check-ignore", "--quiet", "--", declared)
	if err == nil {
		return true, nil
	}
	if gitExitOne(err) {
		return false, nil
	}
	return false, worktreeError("worktree_identity_unreadable", "cannot check worktree ignore state: %v", err)
}

func defaultWorktreeBase(ctx context.Context, projectRoot string) (string, error) {
	raw, err := runWorktreeGit(ctx, projectRoot, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	if err == nil {
		ref := strings.TrimSpace(string(raw))
		if ref == "" || !utf8.ValidString(ref) {
			return "", worktreeError("worktree_base_unresolved", "local origin/HEAD does not name a UTF-8 base ref")
		}
		return ref, nil
	}
	if gitExitOne(err) {
		return "HEAD", nil
	}
	return "", worktreeError("worktree_base_unresolved", "cannot resolve local origin/HEAD: %v", err)
}

// inspectWorktree is read-only. Missing paths become create plans; any
// existing directory not registered to this repository is preserved and refused.
func inspectWorktree(ctx context.Context, projectRoot string, declaration *WorktreeDeclaration) (WorktreePlan, error) {
	declared, err := validateWorktreeDeclaration(declaration)
	if err != nil {
		return WorktreePlan{}, err
	}
	root, path, err := canonicalWorktreePath(projectRoot, declared)
	if err != nil {
		return WorktreePlan{}, err
	}
	records, err := worktreeRegistry(ctx, root)
	if err != nil {
		return WorktreePlan{}, err
	}
	relative, relErr := filepath.Rel(root, path)
	if relErr != nil {
		return WorktreePlan{}, worktreeError("worktree_outside_project", "cannot relate the canonical path to the project")
	}
	ignored, err := worktreeIgnoreState(ctx, root, relative)
	if err != nil {
		return WorktreePlan{}, err
	}
	if record, ok := registeredWorktree(records, path); ok {
		info, statErr := os.Stat(path)
		if record.Locked {
			return WorktreePlan{}, worktreeError("worktree_locked", "%q is locked (%q); inspect it and explicitly unlock or remove it before retrying", path, record.LockReason)
		}
		if record.Prunable || statErr != nil || !info.IsDir() {
			return WorktreePlan{}, worktreeError("worktree_identity_unreadable", "registered worktree is missing or unreadable")
		}
		if record.Branch != "" {
			for i := range records {
				other := &records[i]
				if other == record || other.Branch != record.Branch {
					continue
				}
				return WorktreePlan{}, worktreeError("worktree_branch_already_checked_out", "branch %s is also checked out at %s", record.Branch, other.Path)
			}
		}
		facts, err := observeWorktree(ctx, *record, path)
		if err != nil {
			return WorktreePlan{}, err
		}
		return WorktreePlan{Path: path, Action: WorktreeReuse, DeclaredBase: declaration.Base, GitIgnored: ignored, Facts: &facts}, nil
	}
	if _, statErr := os.Lstat(path); statErr == nil {
		return WorktreePlan{}, worktreeError("worktree_foreign_path", "existing path is not a registered worktree of this repository")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return WorktreePlan{}, worktreeError("worktree_identity_unreadable", "cannot inspect worktree path: %v", statErr)
	}
	base := declaration.Base
	if base == "" {
		base, err = defaultWorktreeBase(ctx, root)
		if err != nil {
			return WorktreePlan{}, err
		}
	}
	commit, err := runWorktreeGit(ctx, root, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil || !validWorktreeCommit(strings.TrimSpace(string(commit))) {
		return WorktreePlan{}, worktreeError("worktree_base_unresolved", "cannot resolve base %q to a commit", base)
	}
	baseCommit := strings.TrimSpace(string(commit))
	date, err := runWorktreeGit(ctx, root, "show", "-s", "--no-show-signature", "--format=%cI", baseCommit)
	if err != nil {
		return WorktreePlan{}, worktreeError("worktree_identity_unreadable", "cannot read the base commit date: %v", err)
	}
	baseTime, err := time.Parse(time.RFC3339, strings.TrimSpace(string(date)))
	if err != nil {
		return WorktreePlan{}, worktreeError("worktree_identity_unreadable", "base commit has no parseable date")
	}
	return WorktreePlan{Path: path, Action: WorktreeCreate, BaseRef: base, BaseCommit: baseCommit, BaseCommitUTC: baseTime.UTC(), DeclaredBase: declaration.Base, GitIgnored: ignored}, nil
}

func applyPreparedWorktree(ctx context.Context, projectRoot string, declaration *WorktreeDeclaration, prepared WorktreePlan) (WorktreePlan, error) {
	observed, err := inspectWorktree(ctx, projectRoot, declaration)
	if err != nil {
		return prepared, err
	}
	if observed.Path != prepared.Path {
		return prepared, worktreeError("worktree_state_changed", "worktree path changed since preparation; prepare again")
	}
	if observed.Action == WorktreeReuse {
		if prepared.Action == WorktreeCreate && (observed.Facts == nil || observed.Facts.Commit != prepared.BaseCommit) {
			return prepared, worktreeError("worktree_base_changed", "the registered tree does not match the prepared creation commit; prepare again and preserve its current work")
		}
		// A prior attempt or the owner may already have registered the prepared
		// path. Keep its current branch and work instead of resetting it.
		prepared.Facts = observed.Facts
		prepared.GitIgnored = observed.GitIgnored
		return prepared, nil
	}
	if prepared.Action != WorktreeCreate {
		return prepared, worktreeError("worktree_state_changed", "the registered worktree disappeared; prepare again before creating it")
	}
	if observed.Action == WorktreeCreate {
		if observed.BaseCommit == "" || observed.BaseCommit != prepared.BaseCommit {
			return prepared, worktreeError("worktree_base_changed", "base commit changed since preparation; prepare again")
		}
		root, candidate, err := canonicalWorktreePath(projectRoot, declaration.Path)
		if err != nil {
			return prepared, err
		}
		if candidate != prepared.Path {
			return prepared, worktreeError("worktree_state_changed", "worktree path changed since preparation; prepare again")
		}
		if _, err := runWorktreeGitWithCancellation(ctx, root, true, "worktree", "add", "--detach", "--", prepared.Path, prepared.BaseCommit); err != nil {
			if gitNeedsFetch(err) {
				return prepared, worktreeError("worktree_fetch_required", "required Git objects are not local; fetch them outside launch and prepare again without replacing any partial checkout")
			}
			return prepared, worktreeError("worktree_create_failed", "git worktree add failed; inspect and preserve the declared path: %v", err)
		}
		records, err := worktreeRegistry(ctx, root)
		if err != nil {
			return prepared, err
		}
		record, ok := registeredWorktree(records, prepared.Path)
		if !ok {
			return prepared, worktreeError("worktree_identity_unreadable", "created worktree is not in this repository's registry")
		}
		if record.Locked {
			return prepared, worktreeError("worktree_locked", "%q is locked (%q); inspect it and explicitly unlock or remove it before retrying", prepared.Path, record.LockReason)
		}
		if record.Commit != "" && record.Commit != prepared.BaseCommit {
			return prepared, worktreeError("worktree_base_changed", "created worktree HEAD does not match the prepared commit")
		}
		facts, err := observeWorktree(ctx, *record, prepared.Path)
		if err != nil {
			return prepared, err
		}
		if facts.Commit != prepared.BaseCommit {
			return prepared, worktreeError("worktree_base_changed", "created worktree HEAD does not match the prepared commit")
		}
		prepared.Facts = &facts
		prepared.DeclaredBase = declaration.Base
	}
	return prepared, nil
}
