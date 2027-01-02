// Package launch trust state uses physical project identity and fails closed
// where that identity is unavailable. Windows callers must surface exit 6
// (action_required); they must never substitute a path-based identity.
package launch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const TrustVersion = 1

type TrustStore struct {
	// stateDir is the trust anchor; dir is the store below it.
	stateDir        string
	dir             string
	projectIdentity string
	legacyDir       string
}

// TrustRecord contains local execution authority for its store. Replace
// overwrites the prior digest, so a semantic change invalidates every prior
// bypass argument and arbitrary-command grant.
type TrustRecord struct {
	Version           int                     `json:"version"`
	ProjectIdentity   string                  `json:"project_identity"`
	SemanticDigest    string                  `json:"semantic_digest"`
	BypassArgs        map[string][]string     `json:"bypass_args,omitempty"`
	ArbitraryCommands []ArbitraryCommandGrant `json:"arbitrary_commands,omitempty"`
}

type ArbitraryCommandGrant struct {
	Name       string            `json:"name"`
	Argv       []string          `json:"argv"`
	EnvOverlay map[string]string `json:"env_overlay,omitempty"`
	Cwd        string            `json:"cwd"`
}

func OpenTrustStore(userStateDir, projectRoot string) (*TrustStore, error) {
	return OpenTrustStoreForBase(userStateDir, projectRoot, "")
}

func OpenTrustStoreForBase(userStateDir, projectRoot, baseRoot string) (*TrustStore, error) {
	if strings.TrimSpace(userStateDir) == "" {
		return nil, fmt.Errorf("user state directory is required")
	}
	projectAbs, err := resolvedPath(projectRoot)
	if err != nil {
		return nil, err
	}
	token, err := stableTreeIdentity(projectAbs)
	if err != nil {
		return nil, fmt.Errorf("resolve project identity: %w", err)
	}
	identity := fsq.PersistedTreeKey(projectAbs, token)
	stateAbs, err := resolvedPath(userStateDir)
	if err != nil {
		return nil, err
	}
	if pathWithin(stateAbs, projectAbs) {
		return nil, fmt.Errorf("trust state directory must be outside the project worktree")
	}
	projectSum := sha256.Sum256([]byte(identity))
	dir := filepath.Join(stateAbs, "launch", "projects", hex.EncodeToString(projectSum[:]))
	if baseRoot != "" {
		baseAbs, err := resolvedPath(baseRoot)
		if err != nil {
			return nil, fmt.Errorf("resolve explicit base root trust scope: %w", err)
		}
		baseSum := sha256.Sum256([]byte(baseAbs))
		dir = filepath.Join(dir, "bases", hex.EncodeToString(baseSum[:]))
	}
	return &TrustStore{
		stateDir:        stateAbs,
		dir:             dir,
		projectIdentity: identity,
	}, nil
}

// OpenSessionTrustStore isolates writes by canonical session path. A missing
// session record can still read the original, exact-plan project grant.
func OpenSessionTrustStore(stateDir, projectRoot, baseRoot, sessionRoot string) (*TrustStore, error) {
	store, err := OpenTrustStoreForBase(stateDir, projectRoot, baseRoot)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(sessionRoot) {
		return nil, fmt.Errorf("trust session root must be absolute")
	}
	path, err := resolvedPath(sessionRoot)
	if err != nil {
		return nil, err
	}
	key := sha256.Sum256([]byte(path))
	store.legacyDir = store.dir
	store.dir = filepath.Join(store.dir, "sessions", hex.EncodeToString(key[:]))
	return store, nil
}

// resolvedPath resolves symlinks in the existing prefix while preserving a
// missing tail. This prevents an apparently external state path from being an
// alias back into the project.
func resolvedPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	prefix := abs
	var tail []string
	for {
		resolved, resolveErr := filepath.EvalSymlinks(prefix)
		if resolveErr == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		}
		if !errors.Is(resolveErr, os.ErrNotExist) {
			return "", resolveErr
		}
		parent := filepath.Dir(prefix)
		if parent == prefix {
			return "", resolveErr
		}
		tail = append(tail, filepath.Base(prefix))
		prefix = parent
	}
}

func pathWithin(path, parent string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (store *TrustStore) Path() string {
	if store == nil {
		return ""
	}
	return filepath.Join(store.dir, "trust.json")
}

// Replace atomically installs the active authority record for this store.
func (store *TrustStore) Replace(record TrustRecord) error {
	if store == nil {
		return fmt.Errorf("missing trust store")
	}
	record.Version = TrustVersion
	record.ProjectIdentity = store.projectIdentity
	if err := validateTrustRecord(record); err != nil {
		return err
	}
	// Replacing launch authority revokes any board resume grant for the old
	// authority. Remove it first so a failed replacement cannot leave it valid.
	if err := store.removeFiles(resumeGrantFilename); err != nil {
		return err
	}
	return store.writeStateJSON("trust.json", record)
}

func (store *TrustStore) writeStateJSON(name string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := ensureAMQHomeFor(store.dir); err != nil {
		return err
	}
	rel, err := filepath.Rel(store.stateDir, filepath.Join(store.dir, name))
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(store.stateDir, rel, data, 0o600)
	return err
}

// ensureAMQHomeFor creates ~/.amq through amqhome, with its symlink check,
// when dir is below it. Without this, the state writer could create ~/.amq
// unchecked.
func ensureAMQHomeFor(dir string) error {
	home, err := amqhome.Dir()
	if err != nil {
		return nil // No home, so dir cannot be below ~/.amq.
	}
	resolvedHome, err := resolvedPath(home)
	if err != nil {
		// An unusual HOME (a file, an unreadable ancestor) matters only
		// when the store is below it; a legacy store elsewhere is unaffected.
		if pathWithin(dir, home) {
			return err
		}
		return nil
	}
	if !pathWithin(dir, resolvedHome) {
		return nil
	}
	_, err = amqhome.EnsureDir()
	return err
}

// LoadForDigest returns no record when the plan changed. Malformed, unreadable,
// cross-project, or overly permissive state is an error and must fail closed.
func (store *TrustStore) LoadForDigest(digest string) (TrustRecord, bool, error) {
	if store == nil {
		return TrustRecord{}, false, fmt.Errorf("missing trust store")
	}
	if !validDigest(digest) {
		return TrustRecord{}, false, fmt.Errorf("invalid requested semantic digest")
	}
	return store.loadForDigests(digest, digest)
}

func (store *TrustStore) loadForDigests(digest, legacyDigest string) (TrustRecord, bool, error) {
	record, legacy, err := store.readWithLegacyFallback()
	if errors.Is(err, os.ErrNotExist) {
		return TrustRecord{}, false, nil
	}
	if err != nil {
		return TrustRecord{}, false, err
	}
	if legacy {
		digest = legacyDigest
	}
	if record.SemanticDigest != digest {
		return TrustRecord{}, false, nil
	}
	return record, true, nil
}

func (store *TrustStore) readWithLegacyFallback() (record TrustRecord, legacy bool, err error) {
	record, err = store.readRecord(store.dir)
	if errors.Is(err, os.ErrNotExist) && store.legacyDir != "" {
		record, err = store.readRecord(store.legacyDir)
		legacy = true
	}
	return record, legacy, err
}

func (store *TrustStore) remove() error {
	return store.removeFiles("trust.json", "facts.json", resumeGrantFilename)
}

func (store *TrustStore) removeFiles(names ...string) error {
	if store == nil {
		return fmt.Errorf("missing trust store")
	}
	identity, err := fsq.SnapshotDeliveryRoot(store.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	root, err := fsq.OpenDeliveryRoot(store.dir, identity)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, name := range names {
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ReplaceWithFacts keeps explanatory facts beside the authority record. Older
// AMQ versions can still read and replace the record without knowing the facts.
// The digest link keeps facts from an interrupted or older write unused;
// rollback drops unlinked facts instead of linking them to a different record.
func (store *TrustStore) ReplaceWithFacts(record TrustRecord, facts *TrustFacts) error {
	if facts == nil || facts.SemanticDigest != "" && facts.SemanticDigest != record.SemanticDigest {
		if err := store.removeFiles("facts.json"); err != nil {
			return err
		}
		return store.Replace(record)
	}
	facts.SemanticDigest = record.SemanticDigest
	if err := store.writeStateJSON("facts.json", facts); err != nil {
		return err
	}
	return store.Replace(record)
}

func (store *TrustStore) readFacts() (*TrustFacts, error) {
	data, err := store.readStateFile(store.dir, "facts.json")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var facts TrustFacts
	if err := decodeStrict(data, &facts); err != nil {
		return nil, fmt.Errorf("decode trust facts: %w", err)
	}
	if facts.Version != trustFactsVersion {
		return nil, fmt.Errorf("unsupported trust facts version %d", facts.Version)
	}
	return &facts, nil
}

func (store *TrustStore) readRecord(dir string) (TrustRecord, error) {
	data, err := store.readStateFile(dir, "trust.json")
	if err != nil {
		return TrustRecord{}, err
	}
	var record TrustRecord
	if err := decodeStrict(data, &record); err != nil {
		return TrustRecord{}, fmt.Errorf("decode trust record: %w", err)
	}
	if err := validateTrustRecord(record); err != nil {
		return TrustRecord{}, err
	}
	if record.ProjectIdentity != store.projectIdentity {
		return TrustRecord{}, fmt.Errorf("trust record belongs to a different project identity")
	}
	return record, nil
}

func (store *TrustStore) readStateFile(dir, name string) ([]byte, error) {
	identity, err := fsq.SnapshotDeliveryRoot(dir)
	if err != nil {
		return nil, err
	}
	root, err := fsq.OpenDeliveryRoot(dir, identity)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	file, info, err := root.OpenRegularNoFollow(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	label := "trust record"
	var reader io.Reader = file
	if name == resumeGrantFilename {
		label = "resume grant"
		reader = io.LimitReader(file, resumeGrantFileLimit+1)
	}
	if info.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("%s permissions are %04o, want 0600", label, info.Mode().Perm())
	}
	data, err := io.ReadAll(reader)
	if name == resumeGrantFilename && len(data) > resumeGrantFileLimit {
		return nil, fmt.Errorf("resume grant exceeds %d bytes: %w", resumeGrantFileLimit, fsq.ErrTooLarge)
	}
	return data, err
}

func validateTrustRecord(record TrustRecord) error {
	if record.Version != TrustVersion {
		return fmt.Errorf("unsupported trust record version %d", record.Version)
	}
	if strings.TrimSpace(record.ProjectIdentity) == "" {
		return fmt.Errorf("project identity is required")
	}
	if !validDigest(record.SemanticDigest) {
		return fmt.Errorf("invalid semantic digest")
	}
	for handle, args := range record.BypassArgs {
		if fsq.ValidateHandle(handle) != nil || len(args) == 0 {
			return fmt.Errorf("invalid bypass arguments for %q", handle)
		}
	}
	seen := make(map[string]struct{}, len(record.ArbitraryCommands))
	for i, grant := range record.ArbitraryCommands {
		if strings.TrimSpace(grant.Name) == "" || len(grant.Argv) == 0 || strings.TrimSpace(grant.Argv[0]) == "" || strings.TrimSpace(grant.Cwd) == "" {
			return fmt.Errorf("arbitrary_commands[%d] is incomplete", i)
		}
		if _, ok := seen[grant.Name]; ok {
			return fmt.Errorf("duplicate arbitrary command grant %q", grant.Name)
		}
		seen[grant.Name] = struct{}{}
		for key := range grant.EnvOverlay {
			if key == "" || strings.ContainsRune(key, '=') {
				return fmt.Errorf("arbitrary_commands[%d] has invalid environment key %q", i, key)
			}
		}
	}
	return nil
}

func validDigest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil
}
