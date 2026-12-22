package workspace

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

// Validate checks the prepared worktree identity and its selection as the seat cwd.
func (worktree *WorktreePlan) Validate(cwd string) error {
	if worktree == nil {
		return nil
	}
	if !filepath.IsAbs(worktree.Path) || filepath.Clean(worktree.Path) != worktree.Path || worktree.Path != cwd {
		return fmt.Errorf("worktree path must be its clean absolute cwd")
	}
	if err := validateWorktreeBase(worktree.DeclaredBase); err != nil {
		return err
	}
	if worktree.Facts != nil && !validWorktreeCommit(worktree.Facts.Commit) {
		return fmt.Errorf("worktree HEAD is not a full commit")
	}
	switch worktree.Action {
	case WorktreeCreate:
		if worktree.BaseRef == "" || !validWorktreeCommit(worktree.BaseCommit) || worktree.BaseCommitUTC.IsZero() {
			return fmt.Errorf("worktree creation lacks a base ref, commit or date")
		}
	case WorktreeReuse:
		if worktree.BaseRef != "" || worktree.BaseCommit != "" || !worktree.BaseCommitUTC.IsZero() {
			return fmt.Errorf("worktree reuse must not apply a creation base")
		}
	default:
		return fmt.Errorf("invalid worktree action %q", worktree.Action)
	}
	return nil
}

var errWorktreeGitOutputOverflow = errors.New("git output exceeds 1 MiB")

// WorktreeError carries a stable reason. Its detail is diagnostic only.
type WorktreeError struct {
	Code, Detail string
	Cause        error
}

func (e *WorktreeError) Error() string {
	if e.Detail == "" {
		return e.Code
	}
	return e.Code + ": " + e.Detail
}

// Unwrap exposes the cause so errors.Is reaches it: a typed refusal keeps
// the caller's own cancellation or deadline visible.
func (e *WorktreeError) Unwrap() error { return e.Cause }

func worktreeError(code, format string, args ...any) error {
	return &WorktreeError{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// ErrorCode returns the stable worktree refusal code, including for a wrapped error.
func ErrorCode(err error) string {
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
	data     bytes.Buffer
	overflow bool
}

func (b *cappedGitOutput) Write(p []byte) (int, error) {
	remaining := (1 << 20) - b.data.Len()
	if len(p) > remaining {
		b.overflow = true
	}
	_, err := b.data.Write(p[:min(len(p), remaining)])
	return len(p), err
}

type gitConfigMode uint8

const (
	gitWorkspaceConfig gitConfigMode = iota
	gitPushRoutingConfig
)

func runWorktreeGit(ctx context.Context, projectRoot string, args ...string) ([]byte, error) {
	return runWorktreeGitWithCancellation(ctx, projectRoot, gitWorkspaceConfig, false, args...)
}

func runWorktreeGitPrepared(ctx context.Context, projectRoot string, overrides []string, args ...string) ([]byte, error) {
	return runWorktreeGitWithOverrides(ctx, projectRoot, gitWorkspaceConfig, false, overrides, args...)
}

func runWorktreeGitWithCancellation(ctx context.Context, projectRoot string, mode gitConfigMode, finishOnCancel bool, args ...string) ([]byte, error) {
	overrides, err := worktreeFilterOverrides(ctx, projectRoot)
	if err != nil {
		return nil, err
	}
	return runWorktreeGitWithOverrides(ctx, projectRoot, mode, finishOnCancel, overrides, args...)
}

// runWorktreeGitWithOverrides runs git with caller-supplied filter overrides so
// a multi-call operation (the worktree audit) reads the filter config once
// instead of inside every invocation.
func runWorktreeGitWithOverrides(ctx context.Context, projectRoot string, mode gitConfigMode, finishOnCancel bool, overrides []string, args ...string) ([]byte, error) {
	argv := []string{"-C", projectRoot,
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.fsmonitor=false",
		"-c", "core.untrackedCache=false",
		"-c", "log.showSignature=false",
	}
	argv = append(argv, overrides...)
	argv = append(argv, args...)
	return runNativeWorktreeGit(ctx, projectRoot, mode, finishOnCancel, argv...)
}

// worktreeConfigExtensionEnabled reports whether extensions.worktreeConfig is
// enabled for the repository. When it is, a linked worktree's config.worktree
// can declare filter.<driver> commands the repo-root config query does not
// see, so the audit must read each removable worktree's own overrides.
func worktreeConfigExtensionEnabled(ctx context.Context, repoRoot string, overrides []string) (bool, error) {
	raw, err := runWorktreeGitWithOverrides(ctx, repoRoot, gitWorkspaceConfig, false, overrides,
		"config", "--includes", "--bool", "--get", "extensions.worktreeconfig")
	if err != nil {
		if gitExitOne(err) {
			return false, nil
		}
		return false, gitStateError("worktree_identity_unreadable", err, "cannot inspect extensions.worktreeConfig: %v")
	}
	return strings.TrimSpace(string(raw)) == "true", nil
}

func worktreeFilterOverrides(ctx context.Context, projectRoot string) ([]string, error) {
	// A config-local override is not catalog-driven and can name any driver.
	// Read effective config, then replace every discovered conversion
	// command. Local, worktree and included config are in scope, so clearing
	// global-config environment is not the only protection against a driver.
	raw, err := runNativeWorktreeGit(ctx, projectRoot, gitWorkspaceConfig, false,
		"-C", projectRoot, "config", "--includes", "--null", "--name-only",
		"--get-regexp", `^filter\..*\.(clean|smudge|process|required)$`)
	if err != nil && !gitExitOne(err) {
		return nil, gitStateError("worktree_identity_unreadable", err, "cannot inspect Git filter configuration: %v")
	}
	drivers := map[string]struct{}{}
	for _, key := range strings.Split(string(raw), "\x00") {
		if key == "" {
			continue
		}
		section, ok := strings.CutPrefix(key, "filter.")
		last := strings.LastIndexByte(section, '.')
		if !ok || last < 1 || last > 256 {
			return nil, worktreeError("worktree_identity_unreadable", "Git returned an invalid filter driver name")
		}
		drivers[section[:last]] = struct{}{}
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
		// With no conversion command and required=false Git passes the bytes through.
		overrides = append(overrides,
			"-c", "filter."+driver+".clean=",
			"-c", "filter."+driver+".smudge=",
			"-c", "filter."+driver+".process=",
			"-c", "filter."+driver+".required=false",
		)
	}
	return overrides, nil
}

func runNativeWorktreeGit(ctx context.Context, projectRoot string, mode gitConfigMode, finishOnCancel bool, argv ...string) ([]byte, error) {
	// Validate both the selected directory entry and its target before starting Git.
	cmd := exec.CommandContext(ctx, "git", argv...)
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(cmd.Path))
	if err != nil {
		return nil, err
	}
	selected := filepath.Join(parent, filepath.Base(cmd.Path))
	target, err := filepath.EvalSymlinks(selected)
	if err != nil {
		return nil, err
	}
	for _, path := range []string{selected, target} {
		if !strings.EqualFold(filepath.VolumeName(projectRoot), filepath.VolumeName(path)) {
			continue
		}
		rel, err := filepath.Rel(projectRoot, path)
		if err != nil {
			return nil, err
		}
		if rel == "." || filepath.IsLocal(rel) {
			return nil, worktreeError("worktree_executable_contained", "git executable is inside the project: %q", path)
		}
	}
	if finishOnCancel {
		// A killed worktree add can leave locked initializing metadata and a
		// partial checkout. Let this already-authorized Git mutation finish;
		// subsequent read-only checks still honor the canceled context.
		cmd.Cancel = func() error { return nil }
	} else {
		cmd.WaitDelay = time.Second
	}
	// Stable diagnostic tokens support the typed offline-fetch refusal.
	environment := StableGitEnvironment(os.Environ())
	if mode == gitPushRoutingConfig {
		environment = pushRoutingGitEnvironment(os.Environ())
	}
	cmd.Env = append(environment, "LC_ALL=C")
	var stdout, stderr cappedGitOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		// Go returns ErrWaitDelay only when the command exited cleanly while a
		// background child kept an output pipe open past WaitDelay.
		err = nil
	}
	if err != nil && ctx.Err() != nil {
		// The kill came from the context, not from Git failing. A caller
		// cancellation stays itself so errors.Is reports it; an expired
		// budget is the typed timeout. Neither is a repository-state fact.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &WorktreeError{Code: "worktree_git_timeout", Detail: fmt.Sprintf("git %s did not finish within its budget", gitCommandName(argv)), Cause: ctx.Err()}
		}
		return nil, fmt.Errorf("git %s: %w", gitCommandName(argv), ctx.Err())
	}
	if stdout.overflow || stderr.overflow {
		return nil, &WorktreeError{Code: "worktree_identity_unreadable", Detail: "git output exceeds 1 MiB", Cause: errWorktreeGitOutputOverflow}
	}
	if err != nil {
		return nil, &worktreeGitCommandError{err: err, stderr: strings.TrimSpace(stderr.data.String())}
	}
	return stdout.data.Bytes(), nil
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

// gitCommandName names the git subcommand for a typed diagnostic.
func gitCommandName(argv []string) string {
	skipNext := false
	for _, arg := range argv {
		if skipNext {
			skipNext = false
			continue
		}
		switch arg {
		case "-C", "-c", "--git-dir", "--work-tree", "--git-path":
			skipNext = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		return arg
	}
	return "git"
}

func gitExitOne(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}

// gitStateError wraps a Git-run failure as a typed state refusal. A refusal
// already typed, a Git timeout, and a caller cancellation pass through
// unchanged: cancellation and deadlines are the caller's facts, never
// evidence about repository state. The error is the final format argument.
func gitStateError(code string, runErr error, format string, args ...any) error {
	if runErr == nil {
		return &WorktreeError{Code: code, Detail: format}
	}
	if ErrorCode(runErr) != "" || errors.Is(runErr, context.Canceled) {
		return runErr
	}
	return worktreeError(code, format, append(args, runErr)...)
}

// PathIn resolves the declared working directory without consulting Git.
func (d *WorktreeDeclaration) PathIn(projectRoot string) (string, error) {
	if d == nil {
		return "", worktreeError("worktree_state_changed", "missing worktree declaration")
	}
	if err := d.Validate(); err != nil {
		return "", err
	}
	_, path, err := canonicalWorktreePath(projectRoot, d.Path)
	return path, err
}

func canonicalWorktreePath(projectRoot, declared string) (string, string, error) {
	root, err := filepath.EvalSymlinks(projectRoot)
	if err != nil {
		return "", "", worktreeError("worktree_identity_unreadable", "cannot resolve the project worktree: %v", err)
	}
	// Validation established a clean, local declaration. Walk from its known
	// root so a missing target cannot hide an existing symlink in a parent.
	current := root
	for component := range strings.SplitSeq(declared, "/") {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return "", "", worktreeError("worktree_identity_unreadable", "cannot inspect worktree path: %v", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", worktreeError("worktree_path_symlink", "%q is a symlink; declare its real path", current)
		}
	}
	return root, filepath.Join(root, declared), nil
}

type gitWorktreeRecord struct {
	Path, Commit, Branch string
	Bare                 bool
	Prunable             bool
	Locked               bool
	LockReason           string
}

func worktreeRegistry(ctx context.Context, projectRoot string) ([]gitWorktreeRecord, error) {
	// Registry metadata runs no content filters, so skip the filter-config probe.
	raw, err := runWorktreeGitWithOverrides(ctx, projectRoot, gitWorkspaceConfig, false, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, gitStateError("worktree_identity_unreadable", err, "cannot list Git worktrees: %v")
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
		case line == "bare":
			current.Bare = true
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

func samePathFile(left, right string) bool {
	left, leftErr := filepath.EvalSymlinks(left)
	right, rightErr := filepath.EvalSymlinks(right)
	return leftErr == nil && rightErr == nil && filepath.Clean(left) == filepath.Clean(right)
}

func sameWorktreePath(left, right string) bool {
	return filepath.Clean(filepath.FromSlash(left)) == filepath.Clean(filepath.FromSlash(right))
}

func observeWorktree(ctx context.Context, projectRoot string, record gitWorktreeRecord, path string) (WorktreeFacts, error) {
	return observeWorktreePrepared(ctx, projectRoot, record, path, nil)
}

func observeWorktreePrepared(ctx context.Context, projectRoot string, record gitWorktreeRecord, path string, overrides []string) (WorktreeFacts, error) {
	// Keep the canonical declaration as the comparison anchor. If the path
	// changes after validation, its differently rooted identity must fail.
	project, err := worktreeGitIdentity(ctx, projectRoot)
	if err != nil {
		return WorktreeFacts{}, err
	}
	actual, err := worktreeGitIdentity(ctx, path)
	if err != nil {
		return WorktreeFacts{}, err
	}
	if project.commonDir != actual.commonDir || !sameWorktreePath(actual.topLevel, path) {
		return WorktreeFacts{}, worktreeError("worktree_foreign_path", "registered path %q now belongs to a different Git repository or worktree", path)
	}
	if sameWorktreePath(path, projectRoot) {
		if actual.gitDir != project.gitDir {
			return WorktreeFacts{}, worktreeError("worktree_foreign_path", "registered primary checkout %q has a different Git administrative identity", path)
		}
	} else if err := verifyLinkedWorktreeIdentity(path, actual); err != nil {
		return WorktreeFacts{}, err
	}
	commit, err := runWorktreeGitPrepared(ctx, path, overrides, "rev-parse", "HEAD")
	if err != nil {
		return WorktreeFacts{}, gitStateError("worktree_identity_unreadable", err, "cannot identify worktree HEAD: %v")
	}
	value := strings.TrimSpace(string(commit))
	if !validWorktreeCommit(value) {
		return WorktreeFacts{}, worktreeError("worktree_identity_unreadable", "worktree HEAD is not a full commit")
	}
	status, err := runWorktreeGitPrepared(ctx, path, overrides, "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "--no-optional-locks", "status", "--ignore-submodules=all", "--porcelain", "--untracked-files=all")
	if err != nil {
		return WorktreeFacts{}, gitStateError("worktree_identity_unreadable", err, "cannot observe worktree status: %v")
	}
	return WorktreeFacts{Branch: record.Branch, Commit: value, Dirty: len(bytes.TrimSpace(status)) != 0}, nil
}

// worktreeGitIdentity returns canonical administrative identities reported by
// the selected checkout, never paths guessed from the registry pathname.
type worktreeGitAdmin struct {
	topLevel  string
	gitDir    string
	commonDir string
}

// GitExitOne reports whether err is an exec.ExitError with exit status 1.
func GitExitOne(err error) bool {
	return gitExitOne(err)
}

// SameWorktreePath reports whether left and right resolve to the same path.
func SameWorktreePath(left, right string) bool {
	return sameWorktreePath(left, right)
}

// WorktreeGitAdmin holds the canonical administrative directories reported by
// Git for one checkout.
type WorktreeGitAdmin struct {
	TopLevel  string
	GitDir    string
	CommonDir string
}

// WorktreeGitIdentity returns canonical administrative identities reported by
// the selected checkout, never paths guessed from the registry pathname.
func WorktreeGitIdentity(ctx context.Context, path string) (WorktreeGitAdmin, error) {
	actual, err := worktreeGitIdentity(ctx, path)
	if err != nil {
		return WorktreeGitAdmin{}, err
	}
	return WorktreeGitAdmin{TopLevel: actual.topLevel, GitDir: actual.gitDir, CommonDir: actual.commonDir}, nil
}

// VerifyLinkedWorktreeIdentity checks that actual identifies a linked
// worktree registered at path.
func VerifyLinkedWorktreeIdentity(path string, actual WorktreeGitAdmin) error {
	return verifyLinkedWorktreeIdentity(path, worktreeGitAdmin{
		topLevel:  actual.TopLevel,
		gitDir:    actual.GitDir,
		commonDir: actual.CommonDir,
	})
}

func worktreeGitIdentity(ctx context.Context, path string) (worktreeGitAdmin, error) {
	args := []string{"rev-parse", "--show-toplevel", "--path-format=absolute", "--absolute-git-dir", "--path-format=absolute", "--git-common-dir"}
	overrides, err := WorktreeFilterOverridesForArgs(ctx, path, args)
	if err != nil {
		return worktreeGitAdmin{}, gitStateError("worktree_identity_unreadable", err, "cannot inspect Git identity at %q: %v", path)
	}
	raw, err := runWorktreeGitWithOverrides(ctx, path, gitWorkspaceConfig, false, overrides, args...)
	if err != nil {
		return worktreeGitAdmin{}, gitStateError("worktree_identity_unreadable", err, "cannot inspect Git identity at %q: %v", path)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	topLevel := lines[0]
	if len(lines) != 3 {
		return worktreeGitAdmin{}, worktreeError("worktree_identity_unreadable", "Git returned an invalid administrative identity for %q", path)
	}
	for i, identity := range lines {
		identity = filepath.FromSlash(identity)
		lines[i] = identity
		if identity == "" || !filepath.IsAbs(identity) {
			return worktreeGitAdmin{}, worktreeError("worktree_identity_unreadable", "Git returned an invalid identity at %q", path)
		}
		resolved, err := filepath.EvalSymlinks(identity)
		if err != nil {
			return worktreeGitAdmin{}, worktreeError("worktree_identity_unreadable", "cannot resolve Git identity at %q: %v", path, err)
		}
		if !filepath.IsAbs(resolved) {
			return worktreeGitAdmin{}, worktreeError("worktree_identity_unreadable", "Git returned a non-canonical identity for %q", path)
		}
		lines[i] = resolved
	}
	return worktreeGitAdmin{topLevel: topLevel, gitDir: lines[1], commonDir: lines[2]}, nil
}

// Git's linked-worktree administrative directory explicitly names both its
// shared common directory and the checkout's .git file. Both are required:
// sharing a repository's common directory does not identify which checkout is
// registered at this seat path. Unreadable or cross-repository metadata keeps
// the original state instead of guessing or repairing another checkout.
func verifyLinkedWorktreeIdentity(path string, actual worktreeGitAdmin) error {
	foreign := worktreeError("worktree_foreign_path", "registered path %q now belongs to a different Git worktree", path)
	if !sameWorktreePath(actual.topLevel, path) {
		return foreign
	}
	relativeAdmin, err := filepath.Rel(actual.commonDir, actual.gitDir)
	parts := strings.Split(relativeAdmin, string(filepath.Separator))
	if err != nil || len(parts) != 2 || parts[0] != "worktrees" || parts[1] == "" || parts[1] == "." || parts[1] == ".." {
		return foreign
	}
	commonReference, err := worktreeAdminReference(actual.gitDir, "commondir")
	if err != nil || !samePathFile(commonReference, actual.commonDir) {
		return foreign
	}
	backlink, err := worktreeAdminReference(actual.gitDir, "gitdir")
	if err != nil || !sameWorktreePath(backlink, filepath.Join(path, ".git")) {
		return foreign
	}
	return nil
}

func worktreeAdminReference(adminDir, name string) (string, error) {
	const maxReferenceSize = 64 * 1024
	data, err := fsq.ReadRegularNoFollowBounded(filepath.Join(adminDir, name), maxReferenceSize)
	if err != nil || !utf8.Valid(data) {
		return "", fmt.Errorf("linked worktree %s is missing or unreadable", name)
	}
	value := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if value == "" || strings.ContainsRune(value, '\x00') {
		return "", fmt.Errorf("linked worktree %s is ambiguous", name)
	}
	path := filepath.FromSlash(value)
	if !filepath.IsAbs(path) {
		path = filepath.Join(adminDir, path)
	}
	return filepath.Clean(path), nil
}

func worktreeIgnoreState(ctx context.Context, projectRoot, declared string, overrides []string) (bool, error) {
	_, err := runWorktreeGitPrepared(ctx, projectRoot, overrides, "check-ignore", "--quiet", "--", declared)
	if err == nil {
		return true, nil
	}
	if gitExitOne(err) {
		return false, nil
	}
	return false, gitStateError("worktree_identity_unreadable", err, "cannot check worktree ignore state: %v")
}

func defaultWorktreeBase(ctx context.Context, projectRoot string, overrides []string) (string, error) {
	raw, err := runWorktreeGitPrepared(ctx, projectRoot, overrides, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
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
	return "", gitStateError("worktree_base_unresolved", err, "cannot resolve local origin/HEAD: %v")
}

// Prepare is read-only. Missing paths become create plans; any
// existing directory not registered to this repository is preserved and refused.
func Prepare(ctx context.Context, projectRoot string, declaration *WorktreeDeclaration) (WorktreePlan, error) {
	if declaration == nil {
		return WorktreePlan{}, worktreeError("worktree_state_changed", "missing worktree declaration")
	}
	declared, err := validateWorktreeDeclaration(declaration)
	if err != nil {
		return WorktreePlan{}, err
	}
	root, path, err := canonicalWorktreePath(projectRoot, declared)
	if err != nil {
		return WorktreePlan{}, err
	}
	// One Prepare is a consistent read operation. Read its filter configuration
	// once and pass the same neutralizing overrides to each Git read instead of
	// repeating an identical config subprocess for every observation.
	overrides, err := worktreeFilterOverrides(ctx, root)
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
	ignored, err := worktreeIgnoreState(ctx, root, relative, overrides)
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
		facts, err := observeWorktreePrepared(ctx, root, *record, path, overrides)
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
		base, err = defaultWorktreeBase(ctx, root, overrides)
		if err != nil {
			return WorktreePlan{}, err
		}
	}
	commit, err := runWorktreeGitPrepared(ctx, root, overrides, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil || !validWorktreeCommit(strings.TrimSpace(string(commit))) {
		return WorktreePlan{}, worktreeError("worktree_base_unresolved", "cannot resolve base %q to a commit", base)
	}
	baseCommit := strings.TrimSpace(string(commit))
	date, err := runWorktreeGitPrepared(ctx, root, overrides, "show", "-s", "--no-show-signature", "--format=%cI", baseCommit)
	if err != nil {
		return WorktreePlan{}, gitStateError("worktree_identity_unreadable", err, "cannot read the base commit date: %v")
	}
	baseTime, err := time.Parse(time.RFC3339, strings.TrimSpace(string(date)))
	if err != nil {
		return WorktreePlan{}, worktreeError("worktree_identity_unreadable", "base commit has no parseable date")
	}
	return WorktreePlan{Path: path, Action: WorktreeCreate, BaseRef: base, BaseCommit: baseCommit, BaseCommitUTC: baseTime.UTC(), DeclaredBase: declaration.Base, GitIgnored: ignored}, nil
}

// Verify rechecks the prepared plan and creates the worktree when authorized.
func Verify(ctx context.Context, projectRoot string, declaration *WorktreeDeclaration, prepared WorktreePlan) (WorktreePlan, error) {
	observed, err := Prepare(ctx, projectRoot, declaration)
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
		if _, err := runWorktreeGitWithCancellation(ctx, root, gitWorkspaceConfig, true, "worktree", "add", "--detach", "--", prepared.Path, prepared.BaseCommit); err != nil {
			if gitNeedsFetch(err) {
				return prepared, worktreeError("worktree_fetch_required", "required Git objects are not local; fetch them outside launch and prepare again without replacing any partial checkout")
			}
			return prepared, gitStateError("worktree_create_failed", err, "git worktree add failed; inspect and preserve the declared path: %v")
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
		facts, err := observeWorktree(ctx, root, *record, prepared.Path)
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
