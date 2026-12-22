package zapworktree

// Zap worktree import: restore worktrees from a zap artifact into a
// repository. The import is all-or-nothing: every path, digest, and size is
// verified before the first effect, every worktree is built in a private
// staging directory inside the destination's git dir, and a failure
// anywhere removes the registered worktrees, the created branches, the
// transaction refs, and the staging directory.

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ZapWorktreeImport restores the artifact's worktrees into repoRoot. Each
// worktree lands at the path recorded in the manifest, or at the path the
// `--at` selection gives for its id. The bundled HEADs and index trees live
// under refs/amq-zap/<tx>/...; recorded branches are restored by name.
func ZapWorktreeImport(ctx context.Context, repo string, artifact string, selected []string, at map[string]string) (*ZapWorktreeManifest, error) {
	repoRoot, err := zapResolveDestination(ctx, repo)
	if err != nil {
		return nil, err
	}
	manifest, bundle, sidecars, err := zapReadArtifact(artifact)
	if err != nil {
		return nil, err
	}
	// Single validation pass: manifest fields, bundle digest, OID lengths,
	// picked paths, --at destinations, and name collisions — all before
	// the first effect.
	if err := zapValidateImport(ctx, repoRoot, manifest, bundle, selected, at); err != nil {
		return nil, err
	}
	picked, err := zapSelectEntries(manifest, selected)
	if err != nil {
		return nil, err
	}
	destinations := make(map[string]string, len(picked))
	for _, entry := range picked {
		destinations[entry.ID] = zapDestinationRelPath(entry, at)
	}
	if err := zapRefuseDestinationCollisions(ctx, repoRoot, picked, destinations); err != nil {
		return nil, err
	}
	for _, entry := range picked {
		if err := zapVerifySidecars(entry, sidecars); err != nil {
			return nil, err
		}
	}
	// A picked id without --at refuses; an unknown --at id refuses.
	for _, entry := range picked {
		if _, hasAt := at[entry.ID]; !hasAt {
			if _, hasPathAt := at[entry.Path]; !hasPathAt {
				return nil, zapRefuse("AT_REQUIRED", "worktree %s (id %s) requires --at %s=PATH", entry.Path, entry.ID, entry.ID)
			}
		}
	}
	for id := range at {
		found := false
		for _, entry := range picked {
			if entry.ID == id || entry.Path == id {
				found = true
				break
			}
		}
		if !found {
			return nil, ZapUsageError(fmt.Sprintf("--at: unknown worktree id %q", id))
		}
	}
	// The lock precedes every repository effect, including the bundle fetch.
	lockPath := filepath.Join(repoRoot, ".git", "amq-zap-import.lock")
	if err := zapCreateExclusive(lockPath); err != nil {
		return nil, err
	}
	defer zapCleanupRemove(lockPath)
	staging, err := os.MkdirTemp(filepath.Join(repoRoot, ".git"), "amq-zap-stage-")
	if err != nil {
		return nil, zapRefuse("IMPORT_FAILED", "cannot create the staging directory: %v", err)
	}
	tx := zapManifestTx(manifest)
	registered := make([]string, 0, len(picked))
	branches := make(map[string]string, len(picked))
	rollback := func(cause error) error {
		for _, path := range registered {
			_, _ = runZapGit(ctx, repoRoot, "worktree", "remove", "--force", path)
		}
		// Disk removal precedes pruning so even a partially registered
		// staged worktree cannot survive a failed build or publication.
		_ = os.RemoveAll(staging)
		for _, path := range registered {
			_ = os.RemoveAll(path)
		}
		_, _ = runZapGit(ctx, repoRoot, "worktree", "prune")
		for branch := range branches {
			_ = zapUpdateRefs(ctx, repoRoot, zapRefCommands(nil, []string{zapBranchRef(branch)}))
		}
		_ = zapDeleteTxRefs(ctx, repoRoot, tx)
		return cause
	}
	if err := zapFetchBundle(ctx, repoRoot, staging, bundle, manifest); err != nil {
		return nil, rollback(err)
	}
	// Bind the manifest to the fetched bundle before any worktree is built:
	// the index and head each staged worktree restores must be exactly the
	// objects the bundle carried, not an unrelated object the destination
	// already holds. Without this check a crafted manifest could name any
	// tree already in the destination and have read-tree install it.
	if err := zapVerifyBundledRefs(ctx, repoRoot, tx, manifest); err != nil {
		return nil, rollback(err)
	}
	for _, entry := range picked {
		stage := filepath.Join(staging, entry.ID)
		if err := zapBuildStagedWorktree(ctx, repoRoot, stage, tx, entry, sidecars); err != nil {
			return nil, rollback(err)
		}
		dest := filepath.Join(repoRoot, filepath.FromSlash(destinations[entry.ID]))
		registered = append(registered, dest)
		if err := zapPublishStaged(ctx, repoRoot, stage, dest, entry, branches); err != nil {
			return nil, rollback(err)
		}
	}
	// A successful import owns no staging directory.
	_ = os.RemoveAll(staging)
	_, _ = runZapGit(ctx, repoRoot, "worktree", "prune")
	result := *manifest
	result.Worktrees = make([]ZapWorktreeEntry, len(picked))
	copy(result.Worktrees, picked)
	for i := range result.Worktrees {
		result.Worktrees[i].Path = destinations[result.Worktrees[i].ID]
	}
	return &result, nil
}

// zapResolveDestination canonicalizes the destination repository root.
func zapResolveDestination(ctx context.Context, repo string) (string, error) {
	repoRoot, err := filepath.Abs(repo)
	if err != nil {
		return "", zapRefuse("UNSAFE_PATH", "cannot resolve the repository: %v", err)
	}
	repoRoot, err = filepath.EvalSymlinks(repoRoot)
	if err != nil {
		return "", zapRefuse("UNSAFE_PATH", "cannot resolve the repository: %v", err)
	}
	top, err := runZapGit(ctx, repoRoot, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", zapRefuse("NOT_A_REPOSITORY", "%s is not a Git repository", repoRoot)
	}
	if !zapSamePath(strings.TrimSpace(top.String()), repoRoot) {
		return "", zapRefuse("NOT_A_REPOSITORY", "%s is a linked worktree; import into the repository root", repoRoot)
	}
	if info, err := os.Stat(filepath.Join(repoRoot, ".git")); err != nil || !info.IsDir() {
		return "", zapRefuse("NOT_A_REPOSITORY", "%s is a linked worktree; import into the repository root", repoRoot)
	}
	if zapFileExists(filepath.Join(repoRoot, ".git", "amq-zap-import.lock")) {
		return "", zapRefuse("IMPORT_IN_PROGRESS", "%s: another import holds the lock", repoRoot)
	}
	return repoRoot, nil
}

// zapSelectEntries picks the manifest entries to import; an empty selection
// imports every entry. A selection may name an id or a recorded path.
func zapSelectEntries(manifest *ZapWorktreeManifest, selected []string) ([]ZapWorktreeEntry, error) {
	if len(selected) == 0 {
		return manifest.Worktrees, nil
	}
	chosen := map[string]bool{}
	for _, declared := range selected {
		found := false
		for _, entry := range manifest.Worktrees {
			if entry.Path == declared || entry.ID == declared {
				if chosen[entry.ID] {
					return nil, zapRefuse("DUPLICATE_WORKTREE", "%s selected twice", declared)
				}
				chosen[entry.ID] = true
				found = true
				break
			}
		}
		if !found {
			return nil, zapRefuse("NOT_IN_ARTIFACT", "%s is not in the artifact", declared)
		}
	}
	picked := make([]ZapWorktreeEntry, 0, len(chosen))
	for _, entry := range manifest.Worktrees {
		if chosen[entry.ID] {
			picked = append(picked, entry)
		}
	}
	return picked, nil
}

// zapDestinationRelPath resolves where one worktree lands: the --at path
// named for its id or recorded path, otherwise the recorded relative path.
func zapDestinationRelPath(entry ZapWorktreeEntry, at map[string]string) string {
	if dest, ok := at[entry.ID]; ok {
		return dest
	}
	if dest, ok := at[entry.Path]; ok {
		return dest
	}
	return entry.Path
}

// zapValidateImport runs every validation that must pass before the
// first repository effect: manifest fields, bundle digest, OID lengths,
// picked entry paths, --at destinations, and name collisions.
func zapValidateImport(ctx context.Context, repoRoot string, manifest *ZapWorktreeManifest, bundle []byte, selected []string, at map[string]string) error {
	if err := zapValidateManifest(ctx, repoRoot, manifest); err != nil {
		return err
	}
	if err := zapCheckBundleDigest(bundle, manifest); err != nil {
		return err
	}
	if err := zapValidateOIDLengths(ctx, repoRoot, manifest); err != nil {
		return err
	}
	picked, err := zapSelectEntries(manifest, selected)
	if err != nil {
		return err
	}
	return zapValidatePickedPaths(picked, at)
}

// zapValidatePickedPaths runs the artifact path validator over every path
// the import will act on, before the first effect. A file path that lies
// under a symlink declared by the same artifact is refused: the write would
// go through it.
func zapValidatePickedPaths(picked []ZapWorktreeEntry, at map[string]string) error {
	type linkKey struct{ id, path string }
	links := map[linkKey]string{}
	for _, entry := range picked {
		if err := zapValidateRelPath("worktree path", entry.Path); err != nil {
			return err
		}
		if len(entry.Files) > zapMaxEntries {
			return zapRefuse("TOO_MANY_FILES", "%s has more than %d selected files", entry.Path, zapMaxEntries)
		}
		// Refuse filename collisions (case-fold and Unicode normalization).
		var names []string
		for _, file := range entry.Files {
			names = append(names, file.Path)
		}
		if err := zapRefuseNameCollisions(entry.Path, names); err != nil {
			return err
		}
	}
	for id, dest := range at {
		if id == "" {
			return zapRefuse("UNSAFE_PATH", "--at: empty worktree id")
		}
		if err := zapValidateRelPath("--at path", dest); err != nil {
			return err
		}
	}
	for _, entry := range picked {
		for _, file := range entry.Files {
			if err := zapValidateRelPath("sidecar path", file.Path); err != nil {
				return err
			}
			if file.Mode == "120000" {
				if strings.ContainsAny(file.Target, "\x00") {
					return zapRefuse("UNSAFE_PATH", "symlink target %q", file.Target)
				}
				links[linkKey{entry.ID, file.Path}] = file.Target
			}
		}
		for _, absent := range entry.Absent {
			if err := zapValidateRelPath("absent path", absent); err != nil {
				return err
			}
		}
	}
	for _, entry := range picked {
		for _, file := range entry.Files {
			for link := range links {
				if link.id != entry.ID || link.path == file.Path {
					continue
				}
				if strings.HasPrefix(file.Path, link.path+"/") {
					return zapRefuse("UNSAFE_PATH", "%s writes through the symlink %s declared by this artifact", file.Path, link.path)
				}
			}
		}
	}
	return nil
}

// zapRefuseDestinationCollisions refuses any destination path or branch
// that the import would have to displace.
func zapRefuseDestinationCollisions(ctx context.Context, repoRoot string, entries []ZapWorktreeEntry, destinations map[string]string) error {
	listed, err := runZapGit(ctx, repoRoot, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return zapRefuse("WORKTREE_LIST_FAILED", "cannot list worktrees: %v", err)
	}
	registered := map[string]bool{}
	checkedOut := map[string]bool{}
	for _, field := range strings.Split(listed.String(), "\x00") {
		path, ok := strings.CutPrefix(field, "worktree ")
		if !ok {
			continue
		}
		registered[filepath.Clean(path)] = true
		if branch, err := runZapGit(ctx, path, "symbolic-ref", "-q", "HEAD"); err == nil {
			checkedOut[strings.TrimSpace(strings.TrimPrefix(branch.String(), "refs/heads/"))] = true
		}
	}
	claimedPaths := map[string]string{}
	claimedBranches := map[string]bool{}
	for _, entry := range entries {
		rel := filepath.Clean(filepath.FromSlash(destinations[entry.ID]))
		dest := filepath.Join(repoRoot, rel)
		for other, id := range claimedPaths {
			if rel == other || strings.HasPrefix(rel, other+string(filepath.Separator)) || strings.HasPrefix(other, rel+string(filepath.Separator)) {
				return zapRefuse("DEST_EXISTS", "%s and %s select overlapping destinations", id, entry.ID)
			}
		}
		claimedPaths[rel] = entry.ID
		if entry.Branch != "" {
			if claimedBranches[entry.Branch] {
				return zapRefuse("BRANCH_CONFLICT", "branch %s is selected more than once", entry.Branch)
			}
			claimedBranches[entry.Branch] = true
		}
		if _, err := os.Lstat(dest); err == nil {
			return zapRefuse("DEST_EXISTS", "%s already exists in the destination", destinations[entry.ID])
		}
		// P0: refuse a symlink in any existing component of the destination
		// path from the repository root. os.MkdirAll and git worktree move
		// follow symlinks; a committed link -> ../outside would write outside
		// the repository.
		if err := zapRefuseParentSymlinks(repoRoot, dest); err != nil {
			return err
		}
		if registered[dest] {
			return zapRefuse("DEST_EXISTS", "%s is a registered worktree of the destination", destinations[entry.ID])
		}
		if entry.Branch == "" {
			continue
		}
		if checkedOut[entry.Branch] {
			return zapRefuse("BRANCH_CONFLICT", "branch %s is checked out in another worktree of the destination", entry.Branch)
		}
		if resolved, err := runZapGit(ctx, repoRoot, "rev-parse", "--verify", "--quiet", zapBranchRef(entry.Branch)); err == nil && strings.TrimSpace(resolved.String()) != "" {
			if strings.TrimSpace(resolved.String()) != entry.HeadOID {
				return zapRefuse("BRANCH_CONFLICT", "branch %s already exists in the destination at a different commit", entry.Branch)
			}
		}
	}
	return nil
}

// zapReadArtifact reads the tar artifact and returns the manifest, bundle,
// and sidecar bytes keyed by "<entry-id>/<path>".
func zapReadArtifact(artifact string) (*ZapWorktreeManifest, []byte, map[string][]byte, error) {
	info, err := os.Stat(artifact)
	if err != nil {
		return nil, nil, nil, zapRefuse("ARTIFACT_UNREADABLE", "cannot read %s: %v", artifact, err)
	}
	if info.Size() > zapMaxArtifact {
		return nil, nil, nil, zapRefuse("ARTIFACT_UNREADABLE", "%s exceeds the %d GiB artifact limit", artifact, zapMaxArtifact>>30)
	}
	file, err := os.Open(artifact)
	if err != nil {
		return nil, nil, nil, zapRefuse("ARTIFACT_UNREADABLE", "cannot read %s: %v", artifact, err)
	}
	defer func() { _ = file.Close() }()
	reader := tar.NewReader(file)
	sidecars := map[string][]byte{}
	var manifest *ZapWorktreeManifest
	var bundle []byte
	sawManifest, sawBundle := false, false
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, nil, zapRefuse("ARTIFACT_CORRUPT", "%s is not a readable zap artifact: %v", artifact, err)
		}
		name := strings.TrimPrefix(header.Name, "./")
		switch {
		case name == "manifest.json":
			raw, err := io.ReadAll(io.LimitReader(reader, 64<<20))
			if err != nil {
				return nil, nil, nil, zapRefuse("ARTIFACT_CORRUPT", "cannot read the manifest: %v", err)
			}
			manifest = &ZapWorktreeManifest{}
			if err := json.Unmarshal(raw, manifest); err != nil {
				return nil, nil, nil, zapRefuse("ARTIFACT_CORRUPT", "the manifest is not valid JSON: %v", err)
			}
			if manifest.Version != zapManifestVersion {
				return nil, nil, nil, zapRefuse("ARTIFACT_CORRUPT", "manifest version %d is not supported", manifest.Version)
			}
			sawManifest = true
		case name == "bundle.pack":
			bundle, err = io.ReadAll(io.LimitReader(reader, zapMaxArtifact))
			if err != nil {
				return nil, nil, nil, zapRefuse("ARTIFACT_CORRUPT", "cannot read the bundle: %v", err)
			}
			sawBundle = true
		case strings.HasPrefix(name, zapSidecarDir+"/"):
			rest := strings.TrimPrefix(name, zapSidecarDir+"/")
			key, rel, found := strings.Cut(rest, "/")
			if !found || key == "" {
				return nil, nil, nil, zapRefuse("ARTIFACT_CORRUPT", "unsafe sidecar entry %q", name)
			}
			if err := zapValidateRelPath("sidecar entry", rel); err != nil {
				return nil, nil, nil, err
			}
			raw, err := io.ReadAll(io.LimitReader(reader, zapMaxSidecarFile+1))
			if err != nil {
				return nil, nil, nil, zapRefuse("ARTIFACT_CORRUPT", "cannot read the sidecar entry %q: %v", name, err)
			}
			if int64(len(raw)) > zapMaxSidecarFile {
				return nil, nil, nil, zapRefuse("FILE_TOO_LARGE", "the sidecar entry %q exceeds the %d MiB limit", name, zapMaxSidecarFile>>20)
			}
			sidecars[rest] = raw
		default:
			return nil, nil, nil, zapRefuse("ARTIFACT_CORRUPT", "unexpected artifact entry %q", name)
		}
	}
	if !sawManifest || !sawBundle {
		return nil, nil, nil, zapRefuse("ARTIFACT_CORRUPT", "the artifact is missing its manifest or bundle")
	}
	if manifest.BundleLen != int64(len(bundle)) {
		return nil, nil, nil, zapRefuse("ARTIFACT_CORRUPT", "bundle length %d does not match the manifest (%d)", len(bundle), manifest.BundleLen)
	}
	return manifest, bundle, sidecars, nil
}

func zapCheckBundleDigest(bundle []byte, manifest *ZapWorktreeManifest) error {
	if zapSHA256Hex(bundle) != manifest.BundleSHA {
		return zapRefuse("DIGEST_MISMATCH", "the bundle digest does not match the manifest")
	}
	return nil
}

// zapFetchBundle fetches the bundle's refs into the destination's private
// namespace. The refs stay: the imported worktrees resolve their HEAD and
// index through them.
func zapFetchBundle(ctx context.Context, repoRoot, staging string, bundle []byte, manifest *ZapWorktreeManifest) error {
	bundlePath := filepath.Join(staging, "import.bundle")
	if err := os.WriteFile(bundlePath, bundle, 0o600); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot stage the bundle: %v", err)
	}
	defer zapCleanupRemove(bundlePath)
	if _, err := runZapGit(ctx, repoRoot, "bundle", "verify", bundlePath); err != nil {
		return zapRefuse("ARTIFACT_CORRUPT", "the Git bundle is not valid: %v", err)
	}
	tx := zapManifestTx(manifest)
	fetchArgs := make([]string, 0, len(manifest.Worktrees)*2+4)
	fetchArgs = append(fetchArgs, "fetch", "--no-tags", "--quiet", bundlePath)
	for _, entry := range manifest.Worktrees {
		fetchArgs = append(fetchArgs,
			zapRefHead(tx, entry.ID)+":"+zapRefHead(tx, entry.ID),
			zapRefIndex(tx, entry.ID)+":"+zapRefIndex(tx, entry.ID))
	}
	if _, err := runZapGit(ctx, repoRoot, fetchArgs...); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot fetch the bundle refs: %v", err)
	}
	return nil
}

// zapVerifyBundledRefs binds the manifest to the bundle that was just
// fetched. For every worktree entry it requires that the transaction head
// ref resolves to entry.HeadOID and is a commit, and the transaction index
// ref resolves to entry.IndexTree and is a tree. A mismatch means the
// manifest names an object the bundle did not carry (or of the wrong type),
// so the destination must refuse before building any worktree. One bounded
// `git cat-file --batch-check` reads every ref in a single Git invocation.
func zapVerifyBundledRefs(ctx context.Context, repoRoot, tx string, manifest *ZapWorktreeManifest) error {
	type want struct {
		ref, oid, kind, path string
	}
	// cat-file --batch-check echoes one output line per input line, in input
	// order, and prints only "<oid> <type>" for a resolvable ref (the ref name
	// is not echoed). Track the expected value positionally.
	var wants []want
	var stdin strings.Builder
	for _, entry := range manifest.Worktrees {
		for _, r := range []want{
			{zapRefHead(tx, entry.ID), entry.HeadOID, "commit", entry.Path},
			{zapRefIndex(tx, entry.ID), entry.IndexTree, "tree", entry.Path},
		} {
			wants = append(wants, r)
			stdin.WriteString(r.ref + "\n")
		}
	}
	out, err := runZapGitStdin(ctx, repoRoot, nil, []byte(stdin.String()), "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return zapRefuse("DIGEST_MISMATCH", "cannot resolve the bundled head and index refs: %v", err)
	}
	lines := make([]string, 0, len(wants))
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	if len(lines) != len(wants) {
		return zapRefuse("DIGEST_MISMATCH", "the bundled ref check returned %d results for %d refs", len(lines), len(wants))
	}
	for i, w := range wants {
		line := lines[i]
		if strings.HasSuffix(line, " missing") {
			return zapRefuse("DIGEST_MISMATCH", "the bundled ref %s for worktree %s is missing from the destination", w.ref, w.path)
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return zapRefuse("DIGEST_MISMATCH", "the bundled ref %s for worktree %s is unresolvable: %q", w.ref, w.path, line)
		}
		oid, kind := fields[0], fields[1]
		if kind != w.kind {
			return zapRefuse("DIGEST_MISMATCH", "the bundled ref %s for worktree %s is a %s, expected a %s", w.ref, w.path, kind, w.kind)
		}
		if oid != w.oid {
			return zapRefuse("DIGEST_MISMATCH", "the bundled ref %s for worktree %s resolves to %s, but the manifest records %s", w.ref, w.path, oid, w.oid)
		}
	}
	return nil
}

func zapManifestTx(manifest *ZapWorktreeManifest) string {
	return strings.TrimPrefix(manifest.BundleRef, zapRefNamespace)
}

func zapRefHead(tx, id string) string { return zapRefNamespace + tx + "/" + id + "/head" }

func zapRefIndex(tx, id string) string { return zapRefNamespace + tx + "/" + id + "/index" }

func zapBranchRef(branch string) string { return "refs/heads/" + branch }

// zapDeleteTxRefs removes every transaction ref the fetch created.
func zapDeleteTxRefs(ctx context.Context, repoRoot, tx string) error {
	listed, err := runZapGit(ctx, repoRoot, "for-each-ref", "--format=%(refname)", zapRefNamespace+tx+"/")
	if err != nil {
		return err
	}
	var refs []string
	for _, line := range strings.Split(listed.String(), "\n") {
		if ref := strings.TrimSpace(line); ref != "" {
			refs = append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	return zapUpdateRefs(ctx, repoRoot, zapRefCommands(nil, refs))
}

// zapCreateExclusive creates a lock file that must not exist yet.
func zapCreateExclusive(path string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, syscall.EEXIST) {
			return zapRefuse("IMPORT_IN_PROGRESS", "%s: another import holds the lock", path)
		}
		return zapRefuse("IMPORT_FAILED", "cannot create the import lock: %v", err)
	}
	return file.Close()
}

// zapBuildStagedWorktree creates one worktree at the staging path from its
// bundled HEAD and index and writes the byte sidecar over it. Nothing
// user-visible exists yet: the worktree still sits in the staging
// directory.
func zapBuildStagedWorktree(ctx context.Context, repoRoot, stage, tx string, entry ZapWorktreeEntry, sidecars map[string][]byte) error {
	headRef := zapRefHead(tx, entry.ID)
	if err := os.MkdirAll(filepath.Dir(stage), 0o755); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot create the staging parent of %s: %v", entry.Path, err)
	}
	if _, err := runZapGit(ctx, repoRoot, "worktree", "add", "--no-checkout", "--detach", stage, headRef); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot create the worktree %s: %v", entry.Path, err)
	}
	if head, err := runZapGit(ctx, stage, "rev-parse", "HEAD"); err != nil || strings.TrimSpace(head.String()) != entry.HeadOID {
		return zapRefuse("DIGEST_MISMATCH", "the worktree %s did not land on %s", entry.Path, entry.HeadOID)
	}
	// Restore the index from the bundled index tree through a temporary
	// index file: read-tree writes the tree into the index named by
	// GIT_INDEX_FILE, which is then moved into place.
	tmpIndex := filepath.Join(zapWorktreeGitDir(stage), "amq-zap-index")
	if _, err := runZapGitEnv(ctx, stage, map[string]string{"GIT_INDEX_FILE": tmpIndex}, "read-tree", entry.IndexTree); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot restore the index of %s: %v", entry.Path, err)
	}
	if err := os.Rename(tmpIndex, filepath.Join(zapWorktreeGitDir(stage), "index")); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot install the index of %s: %v", entry.Path, err)
	}
	return zapWriteSidecar(ctx, stage, entry, sidecars)
}

// zapPublishStaged moves one fully built worktree from the staging area to
// its destination and restores its recorded branch by name. The worktree is
// already registered while staged, so `git worktree move` repoints the
// registration at the destination.
func zapPublishStaged(ctx context.Context, repoRoot, stage, dest string, entry ZapWorktreeEntry, branches map[string]string) error {
	// Defense in depth: refuse symlinked parents before MkdirAll follows them.
	if err := zapRefuseParentSymlinks(repoRoot, dest); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot create the parent of %s: %v", entry.Path, err)
	}
	if _, err := runZapGit(ctx, repoRoot, "worktree", "move", stage, dest); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot publish the worktree %s: %v", entry.Path, err)
	}
	if entry.Branch == "" {
		return nil
	}
	// Create the branch at the HEAD commit when absent (the pre-effect
	// check verified a present branch carries the same commit) and attach
	// the worktree to it.
	if existing := mustRevParse(ctx, repoRoot, zapBranchRef(entry.Branch)); existing == "" {
		commands := zapRefCommands([][2]string{{zapBranchRef(entry.Branch), entry.HeadOID}}, nil)
		if err := zapUpdateRefs(ctx, repoRoot, commands); err != nil {
			return zapRefuse("BRANCH_CONFLICT", "branch %s cannot be created: %v", entry.Branch, err)
		}
		branches[entry.Branch] = entry.HeadOID
	}
	if _, err := runZapGit(ctx, dest, "symbolic-ref", "HEAD", zapBranchRef(entry.Branch)); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot attach %s to branch %s: %v", entry.Path, entry.Branch, err)
	}
	return nil
}

// mustRevParse resolves one ref, returning "" when it does not exist.
func mustRevParse(ctx context.Context, repoRoot, ref string) string {
	out, err := runZapGit(ctx, repoRoot, "rev-parse", "--verify", "--quiet", ref)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out.String())
}

// zapWriteSidecar writes the working bytes recorded at export. Digests and
// sizes were verified in zapVerifySidecars before the first effect; the
// write itself never follows a symlink: regular files land first, symlinks
// last, and every parent component is checked with lstat under the
// worktree root.
func zapWriteSidecar(ctx context.Context, worktree string, entry ZapWorktreeEntry, sidecars map[string][]byte) error {
	if err := zapVerifySidecars(entry, sidecars); err != nil {
		return err
	}
	var regulars, links []ZapWorktreeFile
	for _, file := range entry.Files {
		if file.Mode == "120000" {
			links = append(links, file)
		} else {
			regulars = append(regulars, file)
		}
	}
	for _, file := range regulars {
		raw := sidecars[entry.ID+"/"+file.Path]
		full := filepath.Join(worktree, filepath.FromSlash(file.Path))
		if err := zapWriteNoFollow(worktree, full, raw, zapSidecarMode(file.Mode)); err != nil {
			return zapRefuse("IMPORT_FAILED", "cannot write %s: %v", file.Path, err)
		}
	}
	// Absent paths must stay absent.
	for _, absent := range entry.Absent {
		full := filepath.Join(worktree, filepath.FromSlash(absent))
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			return zapRefuse("IMPORT_FAILED", "cannot keep %s absent: %v", absent, err)
		}
	}
	for _, file := range links {
		full := filepath.Join(worktree, filepath.FromSlash(file.Path))
		if err := zapSymlinkNoFollow(worktree, file.Target, full); err != nil {
			return zapRefuse("IMPORT_FAILED", "cannot write the symlink %s: %v", file.Path, err)
		}
	}
	return nil
}

// zapVerifySidecars checks every recorded digest and size against the
// sidecar bytes before any write.
func zapVerifySidecars(entry ZapWorktreeEntry, sidecars map[string][]byte) error {
	for _, file := range entry.Files {
		key := entry.ID + "/" + file.Path
		raw, ok := sidecars[key]
		if !ok && file.Mode == "120000" {
			continue
		} else if !ok {
			return zapRefuse("ARTIFACT_CORRUPT", "the sidecar lacks %s for worktree %s", file.Path, entry.Path)
		}
		if file.Mode == "120000" {
			continue
		}
		if zapSHA256Hex(raw) != file.SHA256 {
			return zapRefuse("DIGEST_MISMATCH", "the sidecar bytes of %s do not match the manifest", file.Path)
		}
		if int64(len(raw)) != file.Size {
			return zapRefuse("DIGEST_MISMATCH", "the sidecar size of %s does not match the manifest", file.Path)
		}
	}
	return nil
}

// zapWriteNoFollow writes one regular file without ever following a
// symlink: every parent component is checked with lstat, and the final
// open uses O_NOFOLLOW so a racing swap cannot redirect the write.
func zapWriteNoFollow(worktree, full string, raw []byte, mode os.FileMode) error {
	if err := zapMkdirAllNoFollow(worktree, filepath.Dir(full)); err != nil {
		return err
	}
	file, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		if errors.Is(err, syscall.EEXIST) {
			// Checkout or a worktree template left the path behind;
			// replace it, still without following.
			if lstat, statErr := os.Lstat(full); statErr == nil && lstat.Mode().IsRegular() {
				if rmErr := os.Remove(full); rmErr == nil {
					return zapWriteNoFollow(worktree, full, raw, mode)
				}
			}
			return zapRefuse("IMPORT_FAILED", "%s exists and is not a regular file", full)
		}
		return err
	}
	if _, err := file.Write(raw); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// zapSymlinkNoFollow writes one symlink whose parent components are
// verified with lstat; the target is recorded, never followed.
func zapSymlinkNoFollow(worktree, target, full string) error {
	if err := zapMkdirAllNoFollow(worktree, filepath.Dir(full)); err != nil {
		return err
	}
	if err := os.Symlink(target, full); err != nil {
		if errors.Is(err, syscall.EEXIST) {
			if lstat, statErr := os.Lstat(full); statErr == nil && lstat.Mode()&os.ModeSymlink != 0 {
				if rmErr := os.Remove(full); rmErr == nil {
					return os.Symlink(target, full)
				}
			}
			return zapRefuse("IMPORT_FAILED", "%s exists and is not a symlink", full)
		}
		return err
	}
	return nil
}

// zapMkdirAllNoFollow creates dir under root, checking every component
// with lstat so a symlinked ancestor is refused, never followed.
func zapMkdirAllNoFollow(root, dir string) error {
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return zapRefuse("UNSAFE_PATH", "path escapes the worktree: %s", dir)
	}
	if rel == "." {
		return nil
	}
	current := root
	for _, component := range strings.Split(filepath.ToSlash(rel), "/") {
		if component == "" || component == "." {
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return zapRefuse("UNSAFE_PATH", "%s is a symlink", current)
			}
			if !info.IsDir() {
				return zapRefuse("IMPORT_FAILED", "%s is not a directory", current)
			}
			continue
		}
		if !os.IsNotExist(err) {
			return err
		}
		if err := os.Mkdir(current, 0o755); err != nil {
			if os.IsExist(err) {
				continue
			}
			return err
		}
	}
	return nil
}

func zapSidecarMode(gitMode string) os.FileMode {
	if gitMode == "100755" {
		return 0o755
	}
	return 0o644
}

// zapRefuseParentSymlinks walks each existing component of dest from
// repoRoot and refuses if any is a symlink. This prevents os.MkdirAll and
// git worktree move from writing outside the repository through a committed
// symlink (e.g. link -> ../outside).
func zapRefuseParentSymlinks(repoRoot, dest string) error {
	rel, err := filepath.Rel(repoRoot, dest)
	if err != nil {
		return zapRefuse("UNSAFE_PATH", "cannot resolve %s relative to the repository", dest)
	}
	current := repoRoot
	for _, component := range strings.Split(filepath.Dir(rel), string(filepath.Separator)) {
		if component == "." || component == "" {
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			// Remaining components do not exist yet; MkdirAll will create
			// them as real directories.
			return nil
		}
		if err != nil {
			return zapRefuse("UNSAFE_PATH", "cannot inspect %s: %v", current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return zapRefuse("UNSAFE_PATH", "destination parent %s is a symlink; refusing to write through it", current)
		}
		if !info.IsDir() {
			return zapRefuse("UNSAFE_PATH", "destination parent %s is not a directory", current)
		}
	}
	return nil
}

// zapValidateOIDLengths checks that every OID in the manifest matches the
// destination repository's hash length (40 for SHA-1, 64 for SHA-256).
// A 64-hex OID in a SHA-1 repo would silently truncate to the wrong tree.
func zapValidateOIDLengths(ctx context.Context, repoRoot string, manifest *ZapWorktreeManifest) error {
	out, err := runZapGit(ctx, repoRoot, "rev-parse", "--show-object-format")
	if err != nil {
		return zapRefuse("NOT_A_REPOSITORY", "cannot read object format of %s: %v", repoRoot, err)
	}
	format := strings.TrimSpace(out.String())
	wantLen := 40
	if format == "sha256" {
		wantLen = 64
	}
	for _, entry := range manifest.Worktrees {
		for _, oid := range []string{entry.HeadOID, entry.IndexTree} {
			if oid != "" && len(oid) != wantLen {
				return zapRefuse("ARTIFACT_CORRUPT",
					"worktree %s: OID length %d does not match repository hash format %s (%d hex)",
					entry.Path, len(oid), format, wantLen)
			}
		}
	}
	return nil
}
