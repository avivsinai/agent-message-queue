package zapworktree

// Zap worktree export: package the selected worktrees of one repository,
// with all uncommitted work, into one artifact file. Refusals fire before
// any artifact is written.

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
	"golang.org/x/text/unicode/norm"
)

// ZapWorktreeManifest is the artifact's table of contents. Digests bind every
// HEAD, index tree, and sidecar byte so the import can verify what it writes.
type ZapWorktreeManifest struct {
	Version   int                `json:"version"`
	Repo      string             `json:"repo"`
	BundleRef string             `json:"bundle_ref"`
	BundleSHA string             `json:"bundle_sha256"`
	BundleLen int64              `json:"bundle_len"`
	Worktrees []ZapWorktreeEntry `json:"worktrees"`
	Omitted   []string           `json:"omitted"`
	Exported  string             `json:"exported_utc"`
}

// ZapWorktreeEntry is one exported worktree: HEAD, the index snapshot as a
// tree object, and the byte sidecar of its working files.
type ZapWorktreeEntry struct {
	ID        string            `json:"id"`
	Path      string            `json:"path"`
	HeadOID   string            `json:"head_oid"`
	Branch    string            `json:"branch,omitempty"`
	IndexTree string            `json:"index_tree"`
	Files     []ZapWorktreeFile `json:"files"`
	Absent    []string          `json:"absent,omitempty"`
}

// ZapWorktreeFile is one sidecar byte record. Mode is the Git file mode
// (100644, 100755, 120000); a symlink keeps its target unfollowed.
type ZapWorktreeFile struct {
	Path   string `json:"path"`
	Mode   string `json:"mode"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Target string `json:"target,omitempty"`
}

// ZapWorktreeExport packages the selected worktrees of one repository into
// one artifact file. Paths resolve against the repository root; an empty
// selection selects every registered worktree. The repository's index,
// branches, and user refs are unchanged: the transaction-private
// refs/amq-zap/<tx>/... refs used to build the bundle are removed again.
func ZapWorktreeExport(ctx context.Context, repo string, selected []string, artifact string) (*ZapWorktreeManifest, error) {
	repoRoot, worktrees, err := zapResolveSelection(ctx, repo, selected)
	if err != nil {
		return nil, err
	}
	tx, err := zapTransactionID()
	if err != nil {
		return nil, err
	}
	entries := make([]ZapWorktreeEntry, 0, len(worktrees))
	for _, worktree := range worktrees {
		entry, err := zapSnapshotWorktree(ctx, repoRoot, worktree, tx)
		if err != nil {
			return nil, err
		}
		entries = append(entries, *entry)
	}
	// Linked worktrees share the common Git directory. Their .git is a file.
	admin, err := workspace.WorktreeGitIdentity(ctx, repoRoot)
	if err != nil {
		return nil, zapRefuse("WORKTREE_UNREADABLE", "cannot resolve the common Git directory: %v", err)
	}
	omitted, err := zapReportOmissions(ctx, repoRoot, admin.CommonDir, worktrees, entries)
	if err != nil {
		return nil, err
	}
	bundle, err := zapCreateBundle(ctx, repoRoot, admin.CommonDir, tx, entries)
	if err != nil {
		return nil, err
	}
	manifest := &ZapWorktreeManifest{
		Version:   zapManifestVersion,
		Repo:      filepath.Base(repoRoot),
		BundleRef: zapRefNamespace + tx,
		BundleSHA: zapSHA256Hex(bundle),
		BundleLen: int64(len(bundle)),
		Worktrees: entries,
		Omitted:   omitted,
		Exported:  time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}
	if err := zapWriteArtifact(artifact, manifest, bundle, worktrees); err != nil {
		return nil, err
	}
	return manifest, nil
}

// zapResolveSelection canonicalizes the repository and the selected worktrees.
func zapResolveSelection(ctx context.Context, repo string, selected []string) (string, []string, error) {
	repoRoot, err := filepath.Abs(repo)
	if err != nil {
		return "", nil, zapRefuse("UNSAFE_PATH", "cannot resolve the repository: %v", err)
	}
	repoRoot, err = filepath.EvalSymlinks(repoRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, zapRefuse("NOT_A_REPOSITORY", "%s is not a Git repository", repo)
		}
		return "", nil, zapRefuse("UNSAFE_PATH", "cannot resolve the repository: %v", err)
	}
	top, err := runZapGit(ctx, repoRoot, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", nil, zapRefuse("NOT_A_REPOSITORY", "%s is not a Git repository", repoRoot)
	}
	if !zapSamePath(strings.TrimSpace(top.String()), repoRoot) {
		return "", nil, zapRefuse("NOT_A_REPOSITORY", "%s is a worktree of %s; export from the repository root", repoRoot, strings.TrimSpace(top.String()))
	}
	listed, err := runZapGit(ctx, repoRoot, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", nil, zapRefuse("WORKTREE_LIST_FAILED", "cannot list worktrees: %v", err)
	}
	var registered []string
	for _, field := range strings.Split(listed.String(), "\x00") {
		if path, ok := strings.CutPrefix(field, "worktree "); ok && path != "" {
			registered = append(registered, filepath.Clean(path))
		}
	}
	if len(registered) == 0 {
		return "", nil, zapRefuse("NO_WORKTREES", "%s has no worktrees", repoRoot)
	}
	if len(selected) == 0 {
		return repoRoot, registered, nil
	}
	chosen := map[string]bool{}
	for _, declared := range selected {
		path := declared
		if !filepath.IsAbs(path) {
			path = filepath.Join(repoRoot, path)
		}
		path = filepath.Clean(path)
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			if !zapRegistered(registered, resolved) && !zapRegisteredPath(registered, path) {
				return "", nil, zapRefuse("NOT_A_WORKTREE", "%s is not a registered worktree of %s", declared, repoRoot)
			}
		} else if !zapRegisteredPath(registered, path) {
			if os.IsNotExist(err) {
				return "", nil, zapRefuse("NOT_A_WORKTREE", "%s is not a registered worktree of %s", declared, repoRoot)
			}
			return "", nil, zapRefuse("UNSAFE_PATH", "worktree %s: %v", declared, err)
		}
		if zapChosen(chosen, path) {
			return "", nil, zapRefuse("DUPLICATE_WORKTREE", "%s selected twice", declared)
		}
		chosen[path] = true
	}
	ordered := make([]string, 0, len(chosen))
	for _, path := range registered {
		for declared := range chosen {
			if zapSamePath(path, declared) {
				ordered = append(ordered, path)
				break
			}
		}
	}
	return repoRoot, ordered, nil
}

func zapChosen(chosen map[string]bool, path string) bool {
	for declared := range chosen {
		if zapSamePath(declared, path) {
			return true
		}
	}
	return false
}

func zapRegistered(registered []string, resolved string) bool {
	for _, path := range registered {
		if zapSamePath(path, resolved) {
			return true
		}
	}
	return false
}

// zapRegisteredPath compares a declared path against registered worktrees
// across the /private prefix macOS gives temporary directories.
func zapRegisteredPath(registered []string, declared string) bool {
	for _, path := range registered {
		if zapSamePath(path, declared) {
			return true
		}
	}
	return false
}

func zapSamePath(a, b string) bool {
	if a == b {
		return true
	}
	const suffix = "/private"
	if strings.HasPrefix(a, suffix) && b == a[len(suffix):] {
		return true
	}
	if strings.HasPrefix(b, suffix) && a == b[len(suffix):] {
		return true
	}
	return false
}

// zapRefuseAMQRootWorktree refuses to export a worktree whose root is
// itself AMQ root storage: its whole tree is environment state, not repo
// bytes.
func zapRefuseAMQRootWorktree(worktree string) error {
	if zapIsAMQRoot(worktree) {
		return zapRefuse("MEMBERSHIP", "%s is an AMQ root; the workspace codec never carries it", worktree)
	}
	return nil
}

// zapMembershipExcluded reports whether one slash path is excluded from
// the export scope. AMQ root storage and zap control state never move.
// Project configuration moves only when Git tracks it; an untracked copy is
// host-local and stays on its machine.
func zapMembershipExcluded(path string, tracked bool) bool {
	if zapHostLocalProjectConfig(path) {
		return !tracked
	}
	if strings.HasPrefix(path, "meta/zap-") {
		return true
	}
	// Exclude everything under .agent-mail/ at any depth.
	for _, component := range strings.Split(path, "/") {
		if component == ".agent-mail" {
			return true
		}
	}
	return false
}

func zapHostLocalProjectConfig(path string) bool {
	return path == ".amqrc" || path == ".amq/launch.json"
}

// zapIsAMQRoot reports whether a directory holds AMQ root storage.
func zapIsAMQRoot(dir string) bool {
	return zapFileExists(filepath.Join(dir, "meta", "config.json")) && zapFileExists(filepath.Join(dir, "agents"))
}

// zapFindAMQRoots walks the worktree and returns slash-relative paths of
// directories that hold AMQ root storage (both meta/config.json and
// agents/ on disk).
func zapFindAMQRoots(worktree string) []string {
	var roots []string
	_ = filepath.WalkDir(worktree, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		name := d.Name()
		if name == ".git" || name == "node_modules" {
			return filepath.SkipDir
		}
		if zapIsAMQRoot(path) {
			rel, relErr := filepath.Rel(worktree, path)
			if relErr == nil && rel != "." {
				roots = append(roots, filepath.ToSlash(rel))
			}
			return filepath.SkipDir // don't descend into AMQ roots
		}
		return nil
	})
	return roots
}

// zapUnderAMQRoot reports whether a slash path falls under any of the
// given AMQ root prefixes.
func zapUnderAMQRoot(name string, roots []string) bool {
	for _, root := range roots {
		if strings.HasPrefix(name, root+"/") {
			return true
		}
	}
	return false
}

// zapSnapshotWorktree refuses unsafe states, then records the worktree's
// HEAD, index tree, and working bytes.
func zapSnapshotWorktree(ctx context.Context, repoRoot, worktree, tx string) (*ZapWorktreeEntry, error) {
	if err := zapRefuseUnsafeState(ctx, worktree); err != nil {
		return nil, err
	}
	head, err := runZapGit(ctx, worktree, "rev-parse", "HEAD")
	if err != nil {
		return nil, zapRefuse("UNBORN_HEAD", "%s has no commits yet", worktree)
	}
	headOID := strings.TrimSpace(head.String())
	branch := ""
	if ref, err := runZapGit(ctx, worktree, "symbolic-ref", "-q", "HEAD"); err == nil {
		branch = strings.TrimSpace(strings.TrimPrefix(ref.String(), "refs/heads/"))
	}
	// The index snapshot is a tree object built from a copy of the user's
	// index: the user's index file is never opened for write.
	indexCopy, err := zapCopyIndexFile(worktree)
	if err != nil {
		return nil, zapRefuse("INDEX_UNREADABLE", "cannot read the index of %s: %v", worktree, err)
	}
	defer zapCleanupRemove(indexCopy)
	indexTree, err := runZapGitEnv(ctx, worktree, map[string]string{"GIT_INDEX_FILE": indexCopy}, "write-tree")
	if err != nil {
		return nil, zapRefuse("INDEX_UNREADABLE", "cannot snapshot the index of %s: %v", worktree, err)
	}
	entry := &ZapWorktreeEntry{
		ID:        ZapWorktreeID(worktree),
		Path:      zapRelativeWorktree(repoRoot, worktree),
		HeadOID:   headOID,
		Branch:    branch,
		IndexTree: strings.TrimSpace(indexTree.String()),
	}
	if err := zapRefuseAMQRootWorktree(worktree); err != nil {
		return nil, err
	}
	if err := zapCollectFiles(ctx, worktree, entry); err != nil {
		return nil, err
	}
	return entry, nil
}

// ZapWorktreeID identifies the export entry for a canonical absolute worktree path.
func ZapWorktreeID(worktree string) string {
	sum := sha256.Sum256([]byte(worktree))
	return hex.EncodeToString(sum[:6])
}

func zapRelativeWorktree(repoRoot, worktree string) string {
	if rel, err := filepath.Rel(repoRoot, worktree); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.Base(worktree)
}

// zapRefuseUnsafeState implements the refusal list. Every check reads
// repository state only; nothing is written.
func zapRefuseUnsafeState(ctx context.Context, worktree string) error {
	gitDir := zapWorktreeGitDir(worktree)
	stateFiles := []struct {
		path string
		code string
		what string
	}{
		{filepath.Join(gitDir, "MERGE_HEAD"), "MERGE_IN_PROGRESS", "merge in progress"},
		{filepath.Join(gitDir, "rebase-merge"), "REBASE_IN_PROGRESS", "rebase in progress"},
		{filepath.Join(gitDir, "rebase-apply"), "REBASE_IN_PROGRESS", "rebase or am in progress"},
		{filepath.Join(gitDir, "CHERRY_PICK_HEAD"), "CHERRY_PICK_IN_PROGRESS", "cherry-pick in progress"},
		{filepath.Join(gitDir, "REVERT_HEAD"), "REVERT_IN_PROGRESS", "revert in progress"},
		{filepath.Join(gitDir, "BISECT_START"), "BISECT_IN_PROGRESS", "bisect in progress"},
	}
	for _, state := range stateFiles {
		if zapFileExists(state.path) {
			return zapRefuse(state.code, "%s: %s", worktree, state.what)
		}
	}
	if sparse, err := runZapGit(ctx, worktree, "config", "--bool", "core.sparseCheckout"); err == nil && strings.TrimSpace(sparse.String()) == "true" {
		return zapRefuse("SPARSE_CHECKOUT", "%s: sparse checkout", worktree)
	}
	if zapFileExists(filepath.Join(gitDir, "info", "sparse-checkout")) {
		return zapRefuse("SPARSE_CHECKOUT", "%s: sparse checkout", worktree)
	}
	// Shallow is repository state, not worktree state: resolve the common
	// shallow file through git-path (the reply can be repo-relative).
	if shallow, err := runZapGit(ctx, worktree, "rev-parse", "--git-path", "shallow"); err == nil {
		reply := strings.TrimSpace(shallow.String())
		if !filepath.IsAbs(reply) {
			reply = filepath.Join(worktree, filepath.FromSlash(reply))
		}
		if zapFileExists(reply) {
			return zapRefuse("SHALLOW_CLONE", "%s: shallow clone", worktree)
		}
	}
	if promisor, err := runZapGit(ctx, worktree, "config", "--get-regexp", `^remote\..*\.promisor$|^extensions\.partialclone$`); err == nil && strings.TrimSpace(promisor.String()) != "" {
		return zapRefuse("PARTIAL_CLONE", "%s: partial clone", worktree)
	}
	if filters, err := runZapGit(ctx, worktree, "config", "--get-regexp", `^filter\..*\.(clean|smudge|process|required)$`); err == nil && strings.TrimSpace(filters.String()) != "" {
		return zapRefuse("CLEAN_SMUDGE_FILTER", "%s: a clean/smudge filter is configured; LFS and similar filters do not move", worktree)
	}
	// Per-path conversion filters are owned by zapRefusePathFilters, which
	// check-attrs the exact selected population after collection.
	if zapFileExists(filepath.Join(worktree, ".gitmodules")) {
		return zapRefuse("SUBMODULES", "%s: submodules", worktree)
	}
	// assume-unchanged and skip-worktree bits make a byte sidecar lie about
	// the working tree: an entry Git treats as unchanged may differ on disk.
	flags, err := runZapGit(ctx, worktree, "ls-files", "-v", "-z")
	if err != nil {
		return zapRefuse("INDEX_UNREADABLE", "cannot inspect the index of %s: %v", worktree, err)
	}
	for _, field := range strings.Split(flags.String(), "\x00") {
		if len(field) < 2 {
			continue
		}
		switch field[0] {
		case 'h':
			return zapRefuse("ASSUME_UNCHANGED", "%s: assume-unchanged entries in the index", worktree)
		case 'S':
			return zapRefuse("SKIP_WORKTREE", "%s: skip-worktree entries in the index", worktree)
		}
	}
	// Intent-to-add entries (index unchanged, worktree file added) appear as
	// " A" in porcelain v1: the index holds the empty-blob placeholder, not
	// the content.
	status, err := runZapGit(ctx, worktree, "status", "--porcelain", "-z")
	if err != nil {
		return zapRefuse("STATUS_FAILED", "cannot read the status of %s: %v", worktree, err)
	}
	for _, field := range strings.Split(status.String(), "\x00") {
		if len(field) >= 2 && field[0] == ' ' && field[1] == 'A' {
			return zapRefuse("INTENT_TO_ADD", "%s: intent-to-add entries; commit or unstage them", worktree)
		}
	}
	return zapRefuseNestedRepositories(worktree)
}

func zapRefuseNestedRepositories(worktree string) error {
	var nested []string
	err := filepath.WalkDir(worktree, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		name := d.Name()
		if name == ".git" {
			rel, relErr := filepath.Rel(worktree, filepath.Dir(path))
			if relErr != nil {
				return relErr
			}
			if rel != "." {
				nested = append(nested, filepath.ToSlash(rel))
			}
			return filepath.SkipDir
		}
		if strings.HasPrefix(name, ".") || name == "node_modules" {
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return zapRefuse("WORKTREE_UNREADABLE", "cannot walk %s: %v", worktree, err)
	}
	if len(nested) > 0 {
		sort.Strings(nested)
		return zapRefuse("NESTED_REPOSITORY", "%s: nested repository at %s", worktree, nested[0])
	}
	return nil
}

// zapCollectFiles lists the sidecar population: every path tracked in HEAD,
// tracked in the index, or untracked and not ignored. Absent paths are
// recorded, not filled.
func zapCollectFiles(ctx context.Context, worktree string, entry *ZapWorktreeEntry) error {
	headFiles, err := runZapGit(ctx, worktree, "ls-tree", "-r", "-z", "HEAD")
	if err != nil {
		return zapRefuse("UNBORN_HEAD", "cannot read the HEAD tree of %s: %v", worktree, err)
	}
	indexFiles, err := runZapGit(ctx, worktree, "ls-files", "--stage", "-z")
	if err != nil {
		return zapRefuse("INDEX_UNREADABLE", "cannot read the index of %s: %v", worktree, err)
	}
	others, err := runZapGit(ctx, worktree, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return zapRefuse("STATUS_FAILED", "cannot list untracked files of %s: %v", worktree, err)
	}
	modes := map[string]string{}
	for _, field := range strings.Split(headFiles.String(), "\x00") {
		if mode, path, ok := zapParseTreeEntry(field); ok {
			modes[path] = mode
		}
	}
	for _, field := range strings.Split(indexFiles.String(), "\x00") {
		meta, path, found := strings.Cut(field, "\t")
		if !found {
			continue
		}
		if fields := strings.Fields(meta); len(fields) >= 1 {
			modes[path] = fields[0]
		}
	}
	for _, field := range strings.Split(others.String(), "\x00") {
		if field != "" {
			if _, tracked := modes[field]; !tracked {
				modes[field] = ""
			}
		}
	}
	// Find alternate AMQ root subtrees so their storage stays out of the
	// export (P1a). An AMQ root has both meta/config.json and agents/.
	amqRoots := zapFindAMQRoots(worktree)
	names := make([]string, 0, len(modes))
	for name := range modes {
		// Membership applies to every selected worktree, at any depth.
		if zapMembershipExcluded(name, modes[name] != "") {
			continue
		}
		// Exclude paths under any AMQ root subtree.
		if zapUnderAMQRoot(name, amqRoots) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > zapMaxEntries {
		return zapRefuse("TOO_MANY_FILES", "%s has more than %d selected files", worktree, zapMaxEntries)
	}
	if err := zapRefuseNameCollisions(worktree, names); err != nil {
		return err
	}
	if err := zapRefusePathFilters(ctx, worktree, names); err != nil {
		return err
	}
	for _, name := range names {
		if err := zapCollectOne(worktree, name, modes[name], entry); err != nil {
			return err
		}
	}
	return nil
}

// zapRefuseNameCollisions refuses two selected paths that the destination
// filesystem could not tell apart: case folding or Unicode normalization.
func zapRefuseNameCollisions(worktree string, names []string) error {
	// Key on NFC(lowercase) alone: two names that differ only in Unicode
	// normalization (NFC vs NFD) or case fold to the same key.
	seen := map[string]string{}
	for _, name := range names {
		key := normNFC(strings.ToLower(name))
		if first, ok := seen[key]; ok && first != name {
			return zapRefuse("NAME_COLLISION", "%s: %s and %s are not distinguishable on the destination filesystem", worktree, first, name)
		}
		seen[key] = name
	}
	return nil
}

// zapRefusePathFilters refuses any selected path a conversion filter (LFS
// and friends) claims: filter artifacts do not move.
func zapRefusePathFilters(ctx context.Context, worktree string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	var stdin strings.Builder
	for _, name := range names {
		stdin.WriteString(name)
		stdin.WriteString("\x00")
	}
	attrs, err := runZapGitStdin(ctx, worktree, nil, []byte(stdin.String()), "check-attr", "--stdin", "-z", "filter")
	if err != nil {
		return zapRefuse("WORKTREE_UNREADABLE", "cannot read the attributes of %s: %v", worktree, err)
	}
	// check-attr --stdin -z emits one record per path as three NUL
	// fields: path, attribute name, value.
	fields := strings.Split(attrs.String(), "\x00")
	for i := 0; i+2 < len(fields); i += 3 {
		value := fields[i+2]
		if value != "unspecified" && value != "" {
			return zapRefuse("LFS", "%s: a conversion filter (%s) is in effect on selected paths", worktree, value)
		}
	}
	return nil
}

func zapCollectOne(worktree, name, gitMode string, entry *ZapWorktreeEntry) error {
	if err := zapValidateRelPath("collected path", name); err != nil {
		return err
	}
	full := filepath.Join(worktree, filepath.FromSlash(name))
	// Export never reads through a symlinked directory: git reports a path
	// under a replaced directory as deleted, so record it absent.
	if err := zapRefuseSymlinkAncestor(worktree, full); err != nil {
		return err
	}
	info, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			entry.Absent = append(entry.Absent, name)
			return nil
		}
		return zapRefuse("WORKTREE_UNREADABLE", "cannot read %s in %s: %v", name, worktree, err)
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(full)
		if err != nil {
			return zapRefuse("WORKTREE_UNREADABLE", "cannot read the symlink %s in %s: %v", name, worktree, err)
		}
		entry.Files = append(entry.Files, ZapWorktreeFile{Path: name, Mode: "120000", Target: target})
	case info.Mode().IsRegular():
		file := ZapWorktreeFile{Path: name}
		switch gitMode {
		case "100755", "100644", "120000", "":
			// The exec bit comes from the working file, not the index: an
			// unstaged chmod +x must survive the move.
			if info.Mode().Perm()&0o100 != 0 {
				file.Mode = "100755"
			} else {
				file.Mode = "100644"
			}
		default:
			return zapRefuse("UNSUPPORTED_FILE_TYPE", "%s in %s has unsupported index mode %s", name, worktree, gitMode)
		}
		digest, size, err := zapDigestFile(full, zapMaxSidecarFile)
		if err != nil {
			if ZapActionRequired(err) {
				return err
			}
			return zapRefuse("WORKTREE_UNREADABLE", "cannot read %s in %s: %v", name, worktree, err)
		}
		file.Size, file.SHA256 = size, digest
		entry.Files = append(entry.Files, file)
	case info.IsDir():
		return zapRefuseNestedRepository(worktree, name, info)
	default:
		return zapRefuse("UNSUPPORTED_FILE_TYPE", "%s in %s is not a regular file or symlink", name, worktree)
	}
	return nil
}

func zapParseTreeEntry(field string) (mode, path string, ok bool) {
	meta, path, found := strings.Cut(field, "\t")
	if !found {
		return "", "", false
	}
	fields := strings.Fields(meta)
	if len(fields) < 3 {
		return "", "", false
	}
	return fields[0], path, true
}

// zapReportOmissions lists what export leaves behind: stashes, upstream
// settings, non-sample hooks, and ignored paths. The worktree paths are
// the resolved absolute paths ZapWorktreeExport selected, not paths
// rebuilt from the manifest: a sibling worktree does not sit under the
// repository root.
func zapReportOmissions(ctx context.Context, repoRoot, common string, worktrees []string, entries []ZapWorktreeEntry) ([]string, error) {
	var omitted []string
	add := func(format string, args ...any) {
		omitted = append(omitted, fmt.Sprintf(format, args...))
	}
	if stashes, err := runZapGit(ctx, repoRoot, "stash", "list"); err == nil {
		if count := zapNonEmptyLines(stashes.String()); count > 0 {
			what := "entries"
			if count == 1 {
				what = "entry"
			}
			add("%d stash %s", count, what)
		}
	}
	for _, entry := range entries {
		if entry.Branch == "" {
			continue
		}
		if _, err := runZapGit(ctx, repoRoot, "rev-parse", "--abbrev-ref", "--verify", entry.Branch+"@{upstream}"); err == nil {
			add("%s: branch %s keeps its upstream settings on this host", entry.Path, entry.Branch)
		}
	}
	hooks, err := zapNonSampleHooks(common)
	if err != nil {
		return nil, err
	}
	if hooks > 0 {
		what := "hooks"
		if hooks == 1 {
			what = "hook"
		}
		add("%d non-sample Git %s", hooks, what)
	}
	for i, entry := range entries {
		wtPath := filepath.Join(repoRoot, filepath.FromSlash(entry.Path))
		if i < len(worktrees) {
			wtPath = worktrees[i]
		}
		// Report AMQ root subtrees that export excludes. An AMQ root
		// that is also git-ignored is listed once (as AMQ root), not twice.
		amqRoots := zapFindAMQRoots(wtPath)
		for _, root := range amqRoots {
			add("%s: AMQ root %s does not move", entry.Path, root)
		}
		exported := make(map[string]bool, len(entry.Files))
		for _, file := range entry.Files {
			exported[file.Path] = true
		}
		untracked, err := runZapGit(ctx, wtPath, "ls-files", "--others", "-z", "--", ".amqrc", ".amq/launch.json")
		if err != nil {
			return nil, err
		}
		for name := range strings.SplitSeq(untracked.String(), "\x00") {
			if zapHostLocalProjectConfig(name) && !exported[name] {
				add("%s: untracked host-local %s does not move", entry.Path, name)
			}
		}
		ignored, err := zapIgnoredPaths(ctx, wtPath)
		if err != nil {
			return nil, err
		}
		for _, path := range ignored {
			// Suppress a second entry when the same path is already
			// reported as an AMQ root or untracked host-local config.
			if zapUnderAMQRoot(path, amqRoots) || zapHostLocalProjectConfig(path) {
				continue
			}
			add("%s: ignored path %s does not move", entry.Path, path)
		}
	}
	return omitted, nil
}

func zapNonSampleHooks(common string) (int, error) {
	entries, err := os.ReadDir(filepath.Join(common, "hooks"))
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, zapRefuse("WORKTREE_UNREADABLE", "cannot read the hooks directory: %v", err)
	}
	count := 0
	for _, entry := range entries {
		if entry.IsDir() || strings.HasSuffix(entry.Name(), ".sample") {
			continue
		}
		count++
	}
	return count, nil
}

func zapIgnoredPaths(ctx context.Context, worktree string) ([]string, error) {
	ignored, err := runZapGit(ctx, worktree, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return nil, zapRefuse("STATUS_FAILED", "cannot inspect ignored paths for %s: %v", worktree, err)
	}
	var paths []string
	for _, field := range strings.Split(ignored.String(), "\x00") {
		if field != "" {
			paths = append(paths, field)
		}
	}
	sort.Strings(paths)
	return paths, nil
}

// zapCreateBundle builds the artifact's Git bundle from transaction-private
// refs, removes those refs from the source again, and refuses a bundled
// history that carries a bridge identity or an AMQ Remote key.
func zapCreateBundle(ctx context.Context, repoRoot, common, tx string, entries []ZapWorktreeEntry) ([]byte, error) {
	creates := make([][2]string, 0, len(entries)*2)
	refs := make([]string, 0, len(entries)*2)
	for _, entry := range entries {
		headRef := zapRefNamespace + tx + "/" + entry.ID + "/head"
		indexRef := zapRefNamespace + tx + "/" + entry.ID + "/index"
		creates = append(creates, [2]string{headRef, entry.HeadOID}, [2]string{indexRef, entry.IndexTree})
		refs = append(refs, headRef, indexRef)
	}
	if err := zapUpdateRefs(ctx, repoRoot, zapRefCommands(creates, nil)); err != nil {
		return nil, zapRefuse("BUNDLE_FAILED", "cannot stage the transaction refs: %v", err)
	}
	defer func() {
		deletes := make([]string, len(refs))
		copy(deletes, refs)
		_ = zapUpdateRefs(ctx, repoRoot, zapRefCommands(nil, deletes))
	}()
	if err := zapRefuseSecrets(ctx, repoRoot, refs, entries); err != nil {
		return nil, err
	}
	bundlePath := filepath.Join(common, "amq-zap-"+tx+".bundle")
	defer zapCleanupRemove(bundlePath)
	if _, err := runZapGit(ctx, repoRoot, append([]string{"bundle", "create", bundlePath}, refs...)...); err != nil {
		return nil, zapRefuse("BUNDLE_FAILED", "cannot create the Git bundle: %v", err)
	}
	bundle, err := os.ReadFile(bundlePath)
	if err != nil {
		return nil, zapRefuse("BUNDLE_FAILED", "cannot read the Git bundle: %v", err)
	}
	return bundle, nil
}

// zapRefuseSecrets refuses a bridge identity, a host id or an AMQ Remote key
// in the bundle material: the committed history, each worktree's index
// snapshot tree, and each worktree's selected working files. The bundle holds
// the complete history and index, so no path in them is excluded.
func zapRefuseSecrets(ctx context.Context, repoRoot string, refs []string, entries []ZapWorktreeEntry) error {
	paths, err := runZapGit(ctx, repoRoot, append([]string{"log", "--format=", "--name-only", "--no-renames", "--diff-merges=first-parent", "-z"}, refs...)...)
	if err != nil {
		return zapRefuse("BUNDLE_FAILED", "cannot walk the bundled history: %v", err)
	}
	for _, field := range strings.Split(paths.String(), "\x00") {
		if err := zapRefuseSecretPath(field); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		tree, err := runZapGit(ctx, repoRoot, "ls-tree", "-r", "--name-only", "-z", entry.IndexTree)
		if err != nil {
			return zapRefuse("BUNDLE_FAILED", "cannot read the index tree of worktree %s: %v", entry.ID, err)
		}
		for _, field := range strings.Split(tree.String(), "\x00") {
			if err := zapRefuseSecretPath(field); err != nil {
				return err
			}
		}
		for _, file := range entry.Files {
			if err := zapRefuseSecretPath(file.Path); err != nil {
				return err
			}
		}
		for _, absent := range entry.Absent {
			if err := zapRefuseSecretPath(absent); err != nil {
				return err
			}
		}
	}
	return nil
}

// remoteKeyPath matches the key files of AMQ Remote in any queue root: the
// key of a shared session and the key files of a link, also under the staging
// name that a killed writer leaves.
var remoteKeyPath = regexp.MustCompile(`(^|/)extensions/remote/(keys/[^/]+/\.?body\.key|link/[^/]+/\.?(device\.key|local_key\.json|consent_keys\.json))(\.tmp-[^/]+)?$`)

// zapRefuseSecretPath refuses one path that is exactly a 'bridge'
// component followed by a terminal identity or host-id file, or a key file
// of AMQ Remote, at any AMQ root depth. A path that merely ends in identity
// or host-id without the bridge parent (a top-level unrelated identity or
// host-id) is not bridge identity material.
func zapRefuseSecretPath(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	if remoteKeyPath.MatchString(path) {
		return zapRefuse("SECRET_MATERIAL", "the transfer would carry an AMQ Remote key file (%s); remove it from the worktree, the Git index and the history first", path)
	}
	components := strings.Split(path, "/")
	for i, component := range components {
		if component != "bridge" || i+1 >= len(components) {
			continue
		}
		switch components[i+1] {
		case "identity", "host-id":
			return zapRefuse("SECRET_MATERIAL", "the transfer would carry a bridge identity file (%s); remove it from the worktree, the Git index and the history first", path)
		}
	}
	return nil
}

// zapWriteArtifact writes the one artifact file: manifest, bundle, sidecar.
// The bytes land in a sibling temp file first; the artifact path appears
// only when the whole tar is written, so a partial artifact is never
// visible at the destination.
func zapWriteArtifact(path string, manifest *ZapWorktreeManifest, bundle []byte, worktrees []string) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".amq-zap-artifact-")
	if err != nil {
		return zapRefuse("ARTIFACT_UNWRITABLE", "cannot create the artifact temp file: %v", err)
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}()
	if err := os.Chmod(tempPath, 0o600); err != nil {
		return zapRefuse("ARTIFACT_UNWRITABLE", "cannot secure the artifact temp file: %v", err)
	}
	out := temp
	tw := tar.NewWriter(out)
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if err := zapWriteTarEntry(tw, "manifest.json", manifestBytes, false); err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     "bundle.pack",
		Size:     int64(len(bundle)),
		Mode:     0o644,
		Format:   tar.FormatPAX,
	}); err != nil {
		return err
	}
	if _, err := tw.Write(bundle); err != nil {
		return err
	}
	byID := make(map[string]string, len(worktrees))
	for i, entry := range manifest.Worktrees {
		if i < len(worktrees) {
			byID[entry.ID] = worktrees[i]
		}
	}
	for _, entry := range manifest.Worktrees {
		root, ok := byID[entry.ID]
		if !ok {
			return zapRefuse("ARTIFACT_UNWRITABLE", "no source path for worktree %s", entry.ID)
		}
		for _, file := range entry.Files {
			name := zapSidecarDir + "/" + entry.ID + "/" + file.Path
			if file.Mode == "120000" {
				if err := tw.WriteHeader(&tar.Header{
					Typeflag: tar.TypeSymlink,
					Name:     name,
					Linkname: file.Target,
					Mode:     0o777,
					Format:   tar.FormatPAX,
				}); err != nil {
					return err
				}
				continue
			}
			raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file.Path)))
			if err != nil {
				return zapRefuse("WORKTREE_UNREADABLE", "cannot read %s for the artifact: %v", file.Path, err)
			}
			if zapSHA256Hex(raw) != file.SHA256 {
				return zapRefuse("WORKTREE_CHANGED", "%s changed while the artifact was written; retry the export", file.Path)
			}
			if err := zapWriteTarEntry(tw, name, raw, file.Mode == "100755"); err != nil {
				return err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return zapRefuse("ARTIFACT_UNWRITABLE", "cannot write %s: %v", path, err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return zapRefuse("ARTIFACT_UNWRITABLE", "cannot publish %s: %v", path, err)
	}
	return nil
}

// normNFC normalizes one path for the destination-filesystem collision key.
func normNFC(s string) string { return norm.NFC.String(s) }

// zapRefuseSymlinkAncestor refuses any collected path whose parent chain
// contains a symlink: the working bytes would be read through it.
func zapRefuseSymlinkAncestor(worktree, full string) error {
	rel, err := filepath.Rel(worktree, full)
	if err != nil || rel == "." {
		return nil
	}
	components := strings.Split(filepath.ToSlash(rel), "/")
	components = components[:len(components)-1] // the path itself may be a symlink; only its ancestors matter
	current := worktree
	for _, component := range components {
		if component == "" || component == "." || component == ".." {
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err != nil {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return zapRefuse("UNSAFE_PATH", "%s: %s sits under the symlink %s", worktree, full, current)
		}
	}
	return nil
}

// zapRefuseNestedRepository refuses an untracked directory that is itself
// a nested Git repository: its contents are not part of this worktree.
func zapRefuseNestedRepository(worktree, name string, info os.FileInfo) error {
	if info.IsDir() && zapFileExists(filepath.Join(worktree, filepath.FromSlash(name), ".git")) {
		return zapRefuse("NESTED_REPOSITORY", "%s: %s is a nested Git repository; add it as a worktree or submodule", worktree, name)
	}
	return nil
}

// zapNonEmptyLines counts the non-empty lines of one command reply.
func zapNonEmptyLines(text string) int {
	count := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}
