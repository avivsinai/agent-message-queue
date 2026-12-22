// Package harnessidentity keeps the per-user AMQ identity stores bound to
// harness sessions, threads, processes, and conversations under ~/.amq/
// (claude-sessions, codex-threads, exec-records, agy-conversations).
//
// Each store owns its own subdirectory under ~/.amq/ with atomic mode-0600
// JSON files and schema-1 wire layout:
//
//   - claude-sessions: binds a Claude session key — the host application chat
//     id (which survives /clear) or, without a host, the Claude session id —
//     to an AMQ identity under sessions/, with current/ recording the session
//     that currently holds each (root identity, handle). A record whose
//     session is no longer current for its handle is revoked; released records
//     stay as tombstones.
//   - codex-threads: binds a Codex thread id to an AMQ identity under
//     threads/, with current/ recording the thread that currently holds each
//     (root identity, handle), binding history under bindings/, and released
//     tombstones under released/. Codex runs a thread's tool commands without
//     any of the AM_* variables while exposing CODEX_THREAD_ID, so a command
//     finds its identity here by that id. A record whose thread is no longer
//     current for its handle is revoked (replaced by a later coop exec or join
//     for the same handle).
//   - exec-records: records the pid and start identity of each harness process
//     that amq coop exec replaced itself with, so a reader can join harness-
//     owned per-process state (such as Claude Code's sessions/<pid>.json) to
//     an AMQ handle without changing harness argv.
//   - agy-conversations: binds an agy conversation id to an AMQ identity with
//     authoritative transition history under bindings/.
//
// AMQ never deletes records from these stores so released, revoked, or damaged
// records stay distinguishable from sessions AMQ never bound. Only the agy
// store enforces mode-0700 and owner checks on existing directories; the other
// stores check that each directory is a plain directory rather than a symlink.
// All stores keep the owner user's trust boundary and are no defense against
// another process running as the same user.
package harnessidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

// IdentityEnvKeys are the variables that make up an AMQ participant identity.
var IdentityEnvKeys = []string{
	sessionpin.EnvRoot, sessionpin.EnvBaseRoot, sessionpin.EnvSession,
	sessionpin.EnvMe, sessionpin.EnvRootID, sessionpin.EnvBaseRootID,
}

// Identity is an AMQ participant identity: the values of IdentityEnvKeys.
// A store that records an identity for a harness session embeds it, so the
// fields have one JSON form.
type Identity struct {
	Root       string `json:"root"`
	BaseRoot   string `json:"base_root"`
	Session    string `json:"session,omitempty"`
	Me         string `json:"me"`
	RootID     string `json:"root_id"`
	BaseRootID string `json:"base_root_id"`
}

// IdentityFromEnv reads the identity variables from env, a list of KEY=value
// entries; the first entry of a key wins.
func IdentityFromEnv(env []string) Identity {
	get := func(key string) string {
		prefix := key + "="
		for _, entry := range env {
			if v, ok := strings.CutPrefix(entry, prefix); ok {
				return v
			}
		}
		return ""
	}
	return Identity{
		Root: get(sessionpin.EnvRoot), BaseRoot: get(sessionpin.EnvBaseRoot),
		Session: get(sessionpin.EnvSession), Me: get(sessionpin.EnvMe),
		RootID: get(sessionpin.EnvRootID), BaseRootID: get(sessionpin.EnvBaseRootID),
	}
}

// Env returns the identity as the value of each of IdentityEnvKeys.
func (id Identity) Env() map[string]string {
	return map[string]string{
		sessionpin.EnvRoot: id.Root, sessionpin.EnvBaseRoot: id.BaseRoot,
		sessionpin.EnvSession: id.Session, sessionpin.EnvMe: id.Me,
		sessionpin.EnvRootID: id.RootID, sessionpin.EnvBaseRootID: id.BaseRootID,
	}
}

// HolderIdentity is the wake-lock idiom: pid plus kernel start token and boot
// id. A lease is stale only when that holder is proven dead; unverified fails
// closed.
type HolderIdentity struct {
	PID          int    `json:"pid"`
	ProcessStart string `json:"process_start,omitempty"`
	BootID       string `json:"boot_id,omitempty"`
	// PIDNamespace is the pid namespace the pid was read in (Linux); a pid
	// means another process in another namespace.
	PIDNamespace string `json:"pid_namespace,omitempty"`
}

const (
	storeSchema     = 1
	defaultMaxBytes = 4096
)

var lowercaseUUIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type storeLayout struct {
	name     string
	subdirs  []string
	maxBytes int64
	// requirePrivateOwner checks mode 0700 and owner UID on existing directories (agy store only).
	requirePrivateOwner bool
	dirLabel            string
	// checkParentOnOpen includes ~/.amq itself in read-side directory validation (agy store).
	checkParentOnOpen bool
	// continueMissingSub inspects every remaining sibling directory when an earlier sibling is absent (agy store).
	continueMissingSub bool
}

// openStoreDir resolves $HOME/.amq/<name> with its subdirectories. Every
// directory below the home must be a plain directory, not a symlink. With
// create, missing directories are created with mode 0700; without, a missing
// store returns "".
func openStoreDir(layout storeLayout, create bool) (string, error) {
	amqDir, err := amqhome.Dir()
	if create {
		amqDir, err = amqhome.EnsureDir()
	}
	if err != nil {
		return "", err
	}
	store := filepath.Join(amqDir, layout.name)
	dirs := make([]string, 0, len(layout.subdirs)+2)
	if layout.checkParentOnOpen {
		dirs = append(dirs, filepath.Dir(store))
	}
	dirs = append(dirs, store)
	for _, sub := range layout.subdirs {
		dirs = append(dirs, filepath.Join(store, sub))
	}
	for _, cur := range dirs {
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			if !create {
				if cur == filepath.Dir(store) || cur == store {
					return "", nil
				}
				if layout.continueMissingSub {
					continue
				}
				return store, nil
			}
			if err := os.Mkdir(cur, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return "", err
			}
			fi, err = os.Lstat(cur)
		}
		if err != nil {
			return "", err
		}
		if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%s is not a plain directory; refusing", cur)
		}
		if layout.requirePrivateOwner && runtime.GOOS != "windows" {
			if err := ownedfile.ValidatePathOwnership(layout.dirLabel, cur, fi); err != nil {
				return "", err
			}
			if fi.Mode().Perm() != 0o700 {
				return "", fmt.Errorf("%s must be a private writable 0700 directory (got %04o); refusing", cur, fi.Mode().Perm())
			}
		}
	}
	return store, nil
}

// syncStoreDirs makes the store directory, its parents, and optional
// subdirectories durable on every publication, not only when this call created
// them: an earlier publication may have failed after mkdir, or another may
// still be between its mkdir and its sync.
func syncStoreDirs(dir string, subdirs []string, includeGrandparent bool) error {
	dirs := make([]string, 0, len(subdirs)+3)
	if includeGrandparent {
		dirs = append(dirs, filepath.Dir(filepath.Dir(dir)))
	}
	dirs = append(dirs, filepath.Dir(dir), dir)
	for _, sub := range subdirs {
		dirs = append(dirs, filepath.Join(dir, sub))
	}
	for _, d := range dirs {
		if err := fsq.SyncDir(d); err != nil {
			return fmt.Errorf("sync %s: %w", d, err)
		}
	}
	return nil
}

// readStrictJSON decodes a small regular 0600 file at path into dst without
// following a symlink, refusing unknown JSON fields. When missingErr != nil,
// os.ErrNotExist is mapped to missingErr.
func readStrictJSON(path string, maxBytes int64, missingErr error, dst any) (os.FileInfo, error) {
	f, fi, err := fsq.OpenRegularNoFollowBounded(path, maxBytes)
	if errors.Is(err, os.ErrNotExist) && missingErr != nil {
		return nil, missingErr
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("%s is not a small regular 0600 file; refusing", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, maxBytes)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return fi, nil
}

func writeStrictJSON(storeDir, storeName, relPath string, v any, errCtx string) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := fsq.WriteStateFile(filepath.Dir(storeDir), filepath.Join(storeName, relPath), append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("%s: %w", errCtx, err)
	}
	return nil
}

// currentMarkerKey names the current-holder marker of one handle in one root,
// by the root's persisted key so a recreated root starts a new lineage and a
// reboot does not.
func currentMarkerKey(root, rootID, me string) string {
	sum := sha256.Sum256([]byte(fsq.PersistedTreeKey(root, rootID) + "\x00" + me))
	return hex.EncodeToString(sum[:16])
}

func legacyCurrentMarkerKey(rootID, me string) string {
	sum := sha256.Sum256([]byte(rootID + "\x00" + me))
	return hex.EncodeToString(sum[:16])
}

// resolvedPath returns dir with its symlinks resolved, or dir itself when it
// cannot be resolved, so two spellings of one harness directory match (Codex
// canonicalizes CODEX_HOME, and Claude config dirs may traverse symlinks).
func resolvedPath(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(dir)
}
