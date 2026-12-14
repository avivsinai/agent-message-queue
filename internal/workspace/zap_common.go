package workspace

// Shared plumbing for the zap worktree export/import (slice Z1). All Git
// plumbing runs with hooks and filters disabled and never touches the user's
// index, branches, or user refs.

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// zapActionRequired is the typed refusal the zap commands print. The command
// layer maps it to exit 6; the detail is one line.
type zapActionRequired struct {
	Code, Detail string
}

func (e *zapActionRequired) Error() string {
	if e.Detail == "" {
		return e.Code
	}
	return e.Code + ": " + e.Detail
}

func zapRefuse(code, format string, args ...any) error {
	return &zapActionRequired{Code: code, Detail: fmt.Sprintf(format, args...)}
}

var (
	zapTxPattern  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	zapIDPattern  = regexp.MustCompile(`^[0-9a-f]{12}$`)
	zapOIDPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// zapValidateManifest checks every field that later becomes a Git ref,
// object name, or staging path before the import has any repository effect.
// Validation covers unpicked entries too: the bundle fetch names their refs.
// Branch names go through git check-ref-format --branch against the
// destination repo.
func zapValidateManifest(ctx context.Context, repoRoot string, manifest *ZapWorktreeManifest) error {
	tx := zapManifestTx(manifest)
	if !strings.HasPrefix(manifest.BundleRef, zapRefNamespace) || !zapTxPattern.MatchString(tx) {
		return zapRefuse("ARTIFACT_CORRUPT", "manifest bundle ref must be refs/amq-zap/<32 lowercase hex>")
	}
	ids, branches := map[string]bool{}, map[string]bool{}
	for _, entry := range manifest.Worktrees {
		if !zapIDPattern.MatchString(entry.ID) {
			return zapRefuse("ARTIFACT_CORRUPT", "worktree id %q is not 12 lowercase hex characters", entry.ID)
		}
		if ids[entry.ID] {
			return zapRefuse("DUPLICATE_WORKTREE", "worktree id %s occurs twice", entry.ID)
		}
		ids[entry.ID] = true
		if !zapOIDPattern.MatchString(entry.HeadOID) || !zapOIDPattern.MatchString(entry.IndexTree) {
			return zapRefuse("ARTIFACT_CORRUPT", "worktree %s has a malformed head or index object id", entry.ID)
		}
		if entry.Branch != "" {
			if err := zapCheckBranch(ctx, repoRoot, entry.Branch); err != nil {
				return err
			}
			if branches[entry.Branch] {
				return zapRefuse("BRANCH_CONFLICT", "branch %s occurs in more than one selected worktree", entry.Branch)
			}
			branches[entry.Branch] = true
		}
	}
	return nil
}

func zapCheckBranch(ctx context.Context, repoRoot, branch string) error {
	if branch == "" || strings.HasPrefix(branch, "-") || strings.ContainsAny(branch, "\x00\r\n\t ") {
		return zapRefuse("ARTIFACT_CORRUPT", "invalid branch name %q", branch)
	}
	if strings.EqualFold(branch, "HEAD") || branch == "@" {
		return zapRefuse("ARTIFACT_CORRUPT", "branch name %q is not allowed", branch)
	}
	out, err := runZapGit(ctx, repoRoot, "check-ref-format", "--branch", branch)
	if err != nil {
		return zapRefuse("ARTIFACT_CORRUPT", "worktree branch %q is not a valid ref: %v", branch, err)
	}
	if strings.TrimSpace(out.String()) != branch {
		return zapRefuse("ARTIFACT_CORRUPT", "branch %q is a shorthand (expanded to %q)", branch, strings.TrimSpace(out.String()))
	}
	return nil
}

// ZapUsageError builds a typed usage refusal the command layer reports.
func ZapUsageError(detail string) error {
	return &zapActionRequired{Code: "USAGE", Detail: detail}
}

// ZapActionRequired reports whether the error is a typed zap refusal.
func ZapActionRequired(err error) bool {
	var refusal *zapActionRequired
	return errors.As(err, &refusal)
}

// ZapUsage reports whether the error is a usage refusal (exit 2).
func ZapUsage(err error) bool {
	var refusal *zapActionRequired
	return errors.As(err, &refusal) && refusal.Code == "USAGE"
}

const (
	// zapManifestVersion is the artifact schema version.
	zapManifestVersion = 1
	// zapRefNamespace is the transaction-private ref namespace the bundle
	// carries: refs/amq-zap/<tx>/<worktree-id>/{head,index}. The refs live
	// only inside the bundle and the destination: export removes them from
	// the source again.
	zapRefNamespace = "refs/amq-zap/"
	// zapSidecarDir is the artifact directory holding the byte sidecars.
	zapSidecarDir = "sidecar"
	// zapMaxSidecarFile caps one working file at 512 MiB: the sidecar moves
	// source trees, not build outputs or media archives.
	zapMaxSidecarFile = 512 << 20
	// zapMaxArtifact caps the artifact read during import at 32 GiB.
	zapMaxArtifact = 32 << 30
	// zapMaxEntries caps sidecar entries per worktree.
	zapMaxEntries = 200_000
)

// zapValidateRelPath validates one slash-separated repo-relative path used
// anywhere in an artifact: manifest worktree paths, sidecar file paths,
// sidecar keys, and absent paths. It refuses absolute paths, "." or ".."
// components, empty components, any ".git" component in any case, NUL,
// backslash, and anything filepath.IsLocal rejects.
func zapValidateRelPath(what, path string) error {
	if path == "" {
		return zapRefuse("UNSAFE_PATH", "%s: empty path", what)
	}
	if strings.ContainsAny(path, "\x00\\") {
		return zapRefuse("UNSAFE_PATH", "%s: unsafe path %q", what, path)
	}
	for _, component := range strings.Split(path, "/") {
		switch component {
		case "", ".", "..":
			return zapRefuse("UNSAFE_PATH", "%s: unsafe path %q", what, path)
		}
		if strings.EqualFold(component, ".git") {
			return zapRefuse("UNSAFE_PATH", "%s: unsafe path %q", what, path)
		}
	}
	if !filepath.IsLocal(filepath.FromSlash(path)) {
		return zapRefuse("UNSAFE_PATH", "%s: unsafe path %q", what, path)
	}
	return nil
}

type zapGitConfigKey struct{}

type zapGitConfig struct {
	excludes func() string
	mu       sync.Mutex
	filters  map[string][]string
}

// WithZapGitConfig scopes Git discovery to one zap command. A later command
// in the same process must observe new user and repository configuration.
func WithZapGitConfig(ctx context.Context) context.Context {
	return context.WithValue(ctx, zapGitConfigKey{}, &zapGitConfig{
		excludes: sync.OnceValue(zapUserExcludesFile),
		filters:  make(map[string][]string),
	})
}

func (c *zapGitConfig) overrides(ctx context.Context, dir string, args []string) ([]string, error) {
	if c == nil {
		return worktreeFilterOverrides(ctx, dir)
	}
	// Only reuse discovery for metadata commands. Commands that can convert
	// files (including status) must see current branch and worktree filters,
	// even if a checkout was replaced during a transfer.
	switch args[0] {
	case "rev-parse", "config", "ls-files", "ls-tree", "for-each-ref", "symbolic-ref", "check-ref-format", "check-attr",
		"write-tree", "update-ref", "bundle", "log", "cat-file":
	case "stash", "worktree":
		if len(args) < 2 || args[1] != "list" {
			return worktreeFilterOverrides(ctx, dir)
		}
	default:
		return worktreeFilterOverrides(ctx, dir)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if overrides, ok := c.filters[dir]; ok {
		return overrides, nil
	}
	overrides, err := worktreeFilterOverrides(ctx, dir)
	if err == nil {
		c.filters[dir] = overrides
	}
	return overrides, err
}

// runZapGit runs one Git command in dir with hooks disabled and conversion
// filters neutralized.
func runZapGit(ctx context.Context, dir string, args ...string) (*bytes.Buffer, error) {
	return runZapGitStdin(ctx, dir, nil, nil, args...)
}

func runZapGitEnv(ctx context.Context, dir string, env map[string]string, args ...string) (*bytes.Buffer, error) {
	return runZapGitStdin(ctx, dir, env, nil, args...)
}

func runZapGitStdin(ctx context.Context, dir string, env map[string]string, stdin []byte, args ...string) (*bytes.Buffer, error) {
	cfg, _ := ctx.Value(zapGitConfigKey{}).(*zapGitConfig)
	overrides, err := cfg.overrides(ctx, dir, args)
	if err != nil {
		return nil, err
	}
	argv := []string{"-C", dir,
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.fsmonitor=false",
		"-c", "core.untrackedCache=false",
		"-c", "log.showSignature=false",
		"-c", "gc.auto=0",
	}
	// The global config is neutralized, but the user's ignore file still
	// governs what export sees: re-attach core.excludesFile when set.
	resolveExcludes := zapUserExcludesFile
	if cfg != nil {
		resolveExcludes = cfg.excludes
	}
	if excludes := resolveExcludes(); excludes != "" {
		argv = append(argv, "-c", "core.excludesFile="+excludes)
	}
	argv = append(argv, overrides...)
	argv = append(argv, args...)
	cmd := exec.CommandContext(ctx, "git", argv...)
	cmd.Env = append(StableGitEnvironment(os.Environ()),
		"LC_ALL=C", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out bytes.Buffer
	var stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			// Refusals are one typed line: collapse embedded newlines.
			detail = strings.Join(strings.Fields(detail), " ")
			return nil, fmt.Errorf("%w: %s", err, detail)
		}
		return nil, err
	}
	return &out, nil
}

// zapTransactionID mints the random transaction id naming the private refs.
func zapTransactionID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func zapSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// zapCleanupRemove is a best-effort remove for temporary files on an error
// path: the original error is the one that matters.
func zapCleanupRemove(name string) {
	_ = os.Remove(name)
}

func zapFileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// zapWorktreeGitDir resolves a worktree's git directory (the repository's
// .git for the main worktree, the linked git dir otherwise).
func zapWorktreeGitDir(worktree string) string {
	dot := filepath.Join(worktree, ".git")
	info, err := os.Stat(dot)
	if err == nil && info.IsDir() {
		return dot
	}
	if err == nil {
		// A linked worktree: .git is a file naming the real git dir.
		raw, readErr := os.ReadFile(dot)
		if readErr == nil {
			text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(raw)), "gitdir:"))
			if text != "" && text != strings.TrimSpace(string(raw)) {
				if resolved, err := filepath.EvalSymlinks(text); err == nil {
					return resolved
				}
				return text
			}
		}
	}
	return dot
}

// zapCopyIndexFile copies a worktree's index to a temporary file for
// write-tree; the user's index is never opened for write. An absent index
// (nothing staged ever) copies nothing and returns an empty temp file.
func zapCopyIndexFile(worktree string) (string, error) {
	tmp, err := os.CreateTemp("", "amq-zap-index-*.idx")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	if err := tmp.Close(); err != nil {
		zapCleanupRemove(name)
		return "", err
	}
	source := filepath.Join(zapWorktreeGitDir(worktree), "index")
	in, err := os.Open(source)
	if err != nil {
		if os.IsNotExist(err) {
			return name, nil
		}
		zapCleanupRemove(name)
		return "", err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(name, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		zapCleanupRemove(name)
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		zapCleanupRemove(name)
		return "", err
	}
	if err := out.Close(); err != nil {
		zapCleanupRemove(name)
		return "", err
	}
	return name, nil
}

// zapDigestFile returns the hex sha256 and size of a file.
func zapDigestFile(path string, limit int64) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = file.Close() }()
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(file, limit+1))
	if err != nil {
		return "", 0, err
	}
	if n > limit {
		return "", n, zapRefuse("FILE_TOO_LARGE", "%s exceeds the %d MiB sidecar limit", path, limit>>20)
	}
	return hex.EncodeToString(digest.Sum(nil)), n, nil
}

// zapWriteTarEntry writes one regular-file tar entry with the given bytes.
func zapWriteTarEntry(tw *tar.Writer, name string, data []byte, executable bool) error {
	mode := int64(0o644)
	if executable {
		mode = 0o755
	}
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     name,
		Size:     int64(len(data)),
		Mode:     mode,
		Format:   tar.FormatPAX,
	}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// zapUpdateRefs applies git update-ref --stdin commands and returns the
// command's output.
func zapUpdateRefs(ctx context.Context, repoRoot string, commands []byte) error {
	_, err := runZapGitStdin(ctx, repoRoot, nil, commands, "update-ref", "--stdin")
	return err
}

// zapRefCommands builds update-ref --stdin transaction text: updates are
// queued and the trailing "commit" line applies them atomically.
func zapRefCommands(creates [][2]string, deletes []string) []byte {
	var out strings.Builder
	out.WriteString("start\n")
	for _, pair := range creates {
		out.WriteString("update " + pair[0] + " " + strings.TrimSpace(pair[1]) + "\n")
	}
	for _, ref := range deletes {
		out.WriteString("delete " + ref + "\n")
	}
	out.WriteString("commit\n")
	return []byte(out.String())
}

// zapUserExcludesFile resolves the user's core.excludesFile from their real
// global Git config (GIT_CONFIG_GLOBAL is neutralized in zap's Git calls).
func zapUserExcludesFile() string {
	cmd := exec.Command("git", "config", "--global", "--get", "core.excludesFile")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	value := strings.TrimSpace(string(out))
	if value == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(value, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		value = filepath.Join(home, filepath.FromSlash(rest))
	}
	if !filepath.IsAbs(value) {
		return ""
	}
	return value
}
