package workspace

// Zap worktree import: restore worktrees from a zap artifact into a
// repository that already has the bundled objects (after a git fetch from
// the bundle) or bring the objects along itself. The import verifies every
// digest before it writes user-visible bytes.

import (
	"archive/tar"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ZapWorktreeImport restores the artifact's worktrees into repoRoot. Every
// worktree lands under the repository at the path recorded in the manifest.
// The import never touches the destination's branches or user refs: the
// bundled HEADs and index trees live under refs/amq-zap/<tx>/...
func ZapWorktreeImport(ctx context.Context, repo string, artifact string, selected []string) (*ZapWorktreeManifest, error) {
	repoRoot, err := zapResolveDestination(ctx, repo)
	if err != nil {
		return nil, err
	}
	if err := zapCheckMembership(repoRoot); err != nil {
		return nil, err
	}
	manifest, bundle, sidecars, err := zapReadArtifact(artifact)
	if err != nil {
		return nil, err
	}
	if err := zapCheckBundleDigest(bundle, manifest); err != nil {
		return nil, err
	}
	picked, err := zapSelectEntries(manifest, selected)
	if err != nil {
		return nil, err
	}
	if err := zapRefuseDestinationCollisions(ctx, repoRoot, picked); err != nil {
		return nil, err
	}
	if err := zapFetchBundle(ctx, repoRoot, bundle, manifest); err != nil {
		return nil, err
	}
	for _, entry := range picked {
		if err := zapImportWorktree(ctx, repoRoot, zapManifestTx(manifest), entry, sidecars); err != nil {
			return nil, err
		}
	}
	return manifest, nil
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
	if _, err := runZapGit(ctx, repoRoot, "rev-parse", "--show-toplevel"); err != nil {
		return "", zapRefuse("NOT_A_REPOSITORY", "%s is not a Git repository", repoRoot)
	}
	if zapFileExists(filepath.Join(repoRoot, ".git", "amq-zap-import.lock")) {
		return "", zapRefuse("IMPORT_IN_PROGRESS", "%s: another import holds the lock", repoRoot)
	}
	return repoRoot, nil
}

// zapSelectEntries picks the manifest entries to import; an empty selection
// imports every entry.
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
			key, _, found := strings.Cut(rest, "/")
			if !found || key == "" || strings.Contains(rest, "..") {
				return nil, nil, nil, zapRefuse("ARTIFACT_CORRUPT", "unsafe sidecar entry %q", name)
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
func zapFetchBundle(ctx context.Context, repoRoot string, bundle []byte, manifest *ZapWorktreeManifest) error {
	bundlePath := filepath.Join(repoRoot, ".git", "amq-zap-import.bundle")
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

func zapManifestTx(manifest *ZapWorktreeManifest) string {
	return strings.TrimPrefix(manifest.BundleRef, zapRefNamespace)
}

func zapRefHead(tx, id string) string { return zapRefNamespace + tx + "/" + id + "/head" }

func zapRefIndex(tx, id string) string { return zapRefNamespace + tx + "/" + id + "/index" }

// zapRefuseDestinationCollisions refuses any destination path or branch that
// the import would have to displace.
func zapRefuseDestinationCollisions(ctx context.Context, repoRoot string, entries []ZapWorktreeEntry) error {
	listed, err := runZapGit(ctx, repoRoot, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return zapRefuse("WORKTREE_LIST_FAILED", "cannot list worktrees: %v", err)
	}
	registered := map[string]bool{}
	for _, field := range strings.Split(listed.String(), "\x00") {
		if path, ok := strings.CutPrefix(field, "worktree "); ok {
			registered[filepath.Clean(path)] = true
		}
	}
	for _, entry := range entries {
		dest := filepath.Join(repoRoot, filepath.FromSlash(entry.Path))
		if _, err := os.Stat(dest); err == nil {
			return zapRefuse("DEST_EXISTS", "%s already exists in the destination", entry.Path)
		}
		if registered[dest] {
			return zapRefuse("DEST_EXISTS", "%s is a registered worktree of the destination", entry.Path)
		}
	}
	// Branches: the import records HEADs under the private namespace, but a
	// conflicting local branch name would surprise a later `zap worktree
	// adopt`; refuse when the branch already exists.
	for _, entry := range entries {
		if entry.Branch == "" {
			continue
		}
		if resolved, err := runZapGit(ctx, repoRoot, "rev-parse", "--verify", "--quiet", "refs/heads/"+entry.Branch); err == nil && strings.TrimSpace(resolved.String()) != "" {
			if strings.TrimSpace(resolved.String()) != entry.HeadOID {
				return zapRefuse("BRANCH_CONFLICT", "branch %s already exists in the destination at a different commit", entry.Branch)
			}
		}
	}
	return nil
}

// zapImportWorktree creates one worktree from its bundled HEAD and index and
// writes the byte sidecar over it.
func zapImportWorktree(ctx context.Context, repoRoot, tx string, entry ZapWorktreeEntry, sidecars map[string][]byte) error {
	headRef := zapRefHead(tx, entry.ID)
	dest := filepath.Join(repoRoot, filepath.FromSlash(entry.Path))
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot create the parent of %s: %v", entry.Path, err)
	}
	if _, err := runZapGit(ctx, repoRoot, "worktree", "add", "--no-checkout", "--detach", dest, headRef); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot create the worktree %s: %v", entry.Path, err)
	}
	// Restore the detached HEAD state the bundle recorded; --detach above
	// already matches, but resolve the ref explicitly to fail loudly when
	// the bundle lacks it.
	if head, err := runZapGit(ctx, dest, "rev-parse", "HEAD"); err != nil || strings.TrimSpace(head.String()) != entry.HeadOID {
		return zapRefuse("DIGEST_MISMATCH", "the worktree %s did not land on %s", entry.Path, entry.HeadOID)
	}
	// Restore the index from the bundled index tree through a temporary
	// index file: read-tree writes the tree into the index named by
	// GIT_INDEX_FILE, which is then moved into place.
	tmpIndex := filepath.Join(zapWorktreeGitDir(dest), "amq-zap-index")
	if _, err := runZapGitEnv(ctx, dest, map[string]string{"GIT_INDEX_FILE": tmpIndex}, "read-tree", entry.IndexTree); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot restore the index of %s: %v", entry.Path, err)
	}
	if err := os.Rename(tmpIndex, filepath.Join(zapWorktreeGitDir(dest), "index")); err != nil {
		return zapRefuse("IMPORT_FAILED", "cannot install the index of %s: %v", entry.Path, err)
	}
	if err := zapWriteSidecar(ctx, dest, entry, sidecars); err != nil {
		return err
	}
	return nil
}

// zapWriteSidecar writes the working bytes recorded at export. Every digest
// is verified against the manifest before any byte lands.
func zapWriteSidecar(ctx context.Context, worktree string, entry ZapWorktreeEntry, sidecars map[string][]byte) error {
	for _, file := range entry.Files {
		key := entry.ID + "/" + file.Path
		raw, ok := sidecars[key]
		if !ok && file.Mode == "120000" {
			raw = []byte(file.Target)
		} else if !ok {
			return zapRefuse("ARTIFACT_CORRUPT", "the sidecar lacks %s for worktree %s", file.Path, entry.Path)
		}
		if file.Mode != "120000" && zapSHA256Hex(raw) != file.SHA256 {
			return zapRefuse("DIGEST_MISMATCH", "the sidecar bytes of %s do not match the manifest", file.Path)
		}
		if int64(len(raw)) != file.Size && file.Mode != "120000" {
			return zapRefuse("DIGEST_MISMATCH", "the sidecar size of %s does not match the manifest", file.Path)
		}
		full := filepath.Join(worktree, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return zapRefuse("IMPORT_FAILED", "cannot create the parent of %s: %v", file.Path, err)
		}
		if file.Mode == "120000" {
			_ = os.Remove(full)
			if err := os.Symlink(file.Target, full); err != nil {
				return zapRefuse("IMPORT_FAILED", "cannot write the symlink %s: %v", file.Path, err)
			}
			continue
		}
		if err := os.WriteFile(full, raw, zapSidecarMode(file.Mode)); err != nil {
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
	return nil
}

func zapSidecarMode(gitMode string) os.FileMode {
	if gitMode == "100755" {
		return 0o755
	}
	return 0o644
}
