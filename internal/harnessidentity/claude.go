package harnessidentity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// ClaudeRecord is the AMQ identity bound to one Claude Code session.
// ClaudeSession is the session's key (either a Claude session UUID or a host
// application's chat id).
type ClaudeRecord struct {
	Schema        int    `json:"schema"`
	ClaudeSession string `json:"claude_session"`
	ConfigDir     string `json:"config_dir"`
	Released      bool   `json:"released,omitempty"`
	Identity
}

// ErrClaudeNone means no AMQ identity is bound to the Claude session: it was
// never bound, or it released its binding.
var ErrClaudeNone = errors.New("no AMQ identity is bound to this Claude session")

// ClaudeHeldError means another Claude session that still runs holds the handle.
type ClaudeHeldError struct{ ClaudeSession string }

func (e *ClaudeHeldError) Error() string {
	return fmt.Sprintf("Claude session %s holds this handle; release it there first", e.ClaudeSession)
}

// ClaudeUnreadableHolderError means the holder marker of a handle names a
// session whose identity record cannot be read, so whether that session still
// holds the handle is unknown.
type ClaudeUnreadableHolderError struct {
	ClaudeSession, Path string
	Err                 error
}

func (e *ClaudeUnreadableHolderError) Error() string {
	return fmt.Sprintf("the identity record %s of Claude session %s, which holds this handle, cannot be read: %v", e.Path, e.ClaudeSession, e.Err)
}

func (e *ClaudeUnreadableHolderError) Unwrap() error { return e.Err }

var claudeHostSessionRe = regexp.MustCompile(`^local_[0-9a-f-]{8,72}$`)

var claudeLayout = storeLayout{
	name:     "claude-sessions",
	subdirs:  []string{"sessions", "current"},
	maxBytes: defaultMaxBytes,
}

type claudeCurrentRecord struct {
	Schema        int    `json:"schema"`
	ClaudeSession string `json:"claude_session"`
}

// ValidClaudeSession reports whether id has the shape of a Claude session key:
// a Claude Code session id or the id a host application gives a chat.
func ValidClaudeSession(id string) bool {
	return lowercaseUUIDRe.MatchString(id) || ValidClaudeHostSession(id)
}

// ValidClaudeHostSession reports whether id has the shape of the id a host
// application gives a chat.
func ValidClaudeHostSession(id string) bool { return claudeHostSessionRe.MatchString(id) }

// ClaudeSessionsDir is the sessions/ directory of the store below home's AMQ
// home. It exists once any session was bound; a hook gate tests a file in it
// before it starts amq.
func ClaudeSessionsDir(home string) string {
	return filepath.Join(amqhome.Under(home), claudeLayout.name, "sessions")
}

// ClaudeBind durably records r, then makes r.ClaudeSession the holder of its
// (root identity, handle), under the store lock so the record and its holder
// marker change together. Both writes are atomic and synced, and the store's
// directories are synced into their parents first. ClaudeBind refuses with
// *ClaudeHeldError and writes nothing when another unreleased session holds
// the handle and holderRuns reports that the session still runs. A holder that
// no longer runs cannot release its handle, so r's session replaces it: the
// holder marker moves, and the old record stays unreleased, so the old session
// reads as no longer the holder and not as never bound. A session that binds a
// different handle frees its old one. Binding the same session to the same
// identity again succeeds. replaced is the session whose handle r's session
// took, or "" when the handle had no other unreleased holder.
func ClaudeBind(r ClaudeRecord, holderRuns func(holder ClaudeRecord) bool) (replaced string, err error) {
	r.Schema = storeSchema
	r.Released = false
	if err := r.check(); err != nil {
		return "", err
	}
	dir, err := openStoreDir(claudeLayout, true)
	if err != nil {
		return "", err
	}
	err = lock.WithExclusiveFileLock(filepath.Join(dir, ".lock"), func() error {
		if err := syncStoreDirs(dir, claudeLayout.subdirs, true); err != nil {
			return err
		}
		key := currentMarkerKey(r.Root, r.RootID, r.Me)
		other, err := claudeHeldBy(dir, key)
		if err != nil {
			return err
		}
		if other.ClaudeSession != "" && other.ClaudeSession != r.ClaudeSession {
			if holderRuns(other) {
				return &ClaudeHeldError{ClaudeSession: other.ClaudeSession}
			}
			replaced = other.ClaudeSession
		}
		var old ClaudeRecord
		if _, err := readStrictJSON(claudeSessionPath(dir, r.ClaudeSession), claudeLayout.maxBytes, ErrClaudeNone, &old); err == nil &&
			old.check() == nil && old.ClaudeSession == r.ClaudeSession && !old.Released &&
			currentMarkerKey(old.Root, old.RootID, old.Me) != key {
			// A session bound to another handle gives that handle up. The marker
			// cannot be deleted safely, so it keeps no holder.
			if err := claudeClearHolder(dir, old); err != nil {
				return err
			}
		}
		if err := writeStrictJSON(dir, claudeLayout.name, filepath.Join("sessions", r.ClaudeSession+".json"), r, "record the Claude session identity"); err != nil {
			return err
		}
		return claudeWriteHolder(dir, key, r.ClaudeSession)
	})
	if err != nil {
		return "", err
	}
	return replaced, nil
}

// ClaudeRelease gives up the session's binding under the store lock: the record
// stays with Released set, and the handle has no holder when the session was
// its holder. It returns the record as it was before the release, and freed
// false when another session had taken the handle, which that session keeps. A
// session that is already released returns its record and ErrClaudeNone.
func ClaudeRelease(claudeSession, configDir string) (out ClaudeRecord, freed bool, err error) {
	if !ValidClaudeSession(claudeSession) {
		return ClaudeRecord{}, false, fmt.Errorf("%q is not a Claude session key", claudeSession)
	}
	dir, err := openStoreDir(claudeLayout, false)
	if err != nil {
		return ClaudeRecord{}, false, err
	}
	if dir == "" {
		return ClaudeRecord{}, false, ErrClaudeNone
	}
	err = lock.WithExclusiveFileLock(filepath.Join(dir, ".lock"), func() error {
		r, err := readClaudeSessionRecord(dir, claudeSession, configDir)
		if err != nil {
			return err
		}
		out = r
		if r.Released {
			return ErrClaudeNone
		}
		if err := syncStoreDirs(dir, claudeLayout.subdirs, true); err != nil {
			return err
		}
		holder, err := claudeReadHolder(dir, currentMarkerKey(r.Root, r.RootID, r.Me))
		if err != nil {
			return err
		}
		if holder == claudeSession {
			if err := claudeClearHolder(dir, r); err != nil {
				return err
			}
			freed = true
		}
		released := r
		released.Released = true
		return writeStrictJSON(dir, claudeLayout.name, filepath.Join("sessions", released.ClaudeSession+".json"), released, "record the Claude session identity")
	})
	if err != nil && !errors.Is(err, ErrClaudeNone) {
		return ClaudeRecord{}, false, err
	}
	return out, freed, err
}

// ClaudeHolder returns the session key that holds handle me in the root at root
// with identity token rootID: the session the handle's holder marker names,
// when that session's record is unreleased and still binds this handle. ok is
// false when no session holds the handle.
func ClaudeHolder(root, rootID, me string) (claudeSession string, ok bool, err error) {
	dir, err := openStoreDir(claudeLayout, false)
	if err != nil || dir == "" {
		return "", false, err
	}
	holder, err := claudeHeldBy(dir, currentMarkerKey(root, rootID, me))
	if err != nil || holder.ClaudeSession == "" {
		return "", false, err
	}
	return holder.ClaudeSession, true, nil
}

// ClaudeHolders returns the records of the sessions that hold handle me in the
// tree rootID under any spelling of its path: records match by tree identity
// and handle. A record that cannot be read is an error, as it may hold me.
func ClaudeHolders(rootID, me string) ([]ClaudeRecord, error) {
	dir, err := openStoreDir(claudeLayout, false)
	if err != nil || dir == "" {
		return nil, err
	}
	names, err := os.ReadDir(filepath.Join(dir, "sessions"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var out []ClaudeRecord
	for _, name := range names {
		session, ok := strings.CutSuffix(name.Name(), ".json")
		if !ok || !ValidClaudeSession(session) {
			continue
		}
		var r ClaudeRecord
		_, err := readStrictJSON(claudeSessionPath(dir, session), claudeLayout.maxBytes, ErrClaudeNone, &r)
		if err == nil {
			if checkErr := r.check(); checkErr != nil {
				err = fmt.Errorf("%s: %w", claudeSessionPath(dir, session), checkErr)
			}
		}
		if err != nil && !errors.Is(err, ErrClaudeNone) {
			return nil, fmt.Errorf("the identity record of Claude session %s cannot be read: %w", session, err)
		}
		if err != nil || r.Me != me || !fsq.SamePersistedTreeIdentity(r.RootID, rootID) {
			continue
		}
		holder, err := claudeHeldBy(dir, currentMarkerKey(r.Root, r.RootID, r.Me))
		if err != nil {
			return nil, err
		}
		if holder.ClaudeSession == r.ClaudeSession {
			out = append(out, holder)
		}
	}
	return out, nil
}

// ClaudeLookup returns the identity bound to claudeSession under configDir. It
// returns ErrClaudeNone when AMQ never bound one or the session released it,
// and an error when the record is damaged, belongs to another Claude config
// directory, or is no longer the holder of its handle.
func ClaudeLookup(claudeSession, configDir string) (ClaudeRecord, error) {
	if !ValidClaudeSession(claudeSession) {
		return ClaudeRecord{}, fmt.Errorf("%q is not a Claude session key", claudeSession)
	}
	dir, err := openStoreDir(claudeLayout, false)
	if err != nil {
		return ClaudeRecord{}, err
	}
	if dir == "" {
		return ClaudeRecord{}, ErrClaudeNone
	}
	r, err := readClaudeSessionRecord(dir, claudeSession, configDir)
	if err != nil {
		return ClaudeRecord{}, err
	}
	if r.Released {
		return ClaudeRecord{}, ErrClaudeNone
	}
	var cur claudeCurrentRecord
	if _, err := readStrictJSON(claudeCurrentPath(dir, currentMarkerKey(r.Root, r.RootID, r.Me)), claudeLayout.maxBytes, ErrClaudeNone, &cur); err != nil {
		if errors.Is(err, ErrClaudeNone) {
			return ClaudeRecord{}, fmt.Errorf("the Claude session %s has an identity record but no holder record for %s", claudeSession, r.Me)
		}
		return ClaudeRecord{}, err
	}
	if cur.ClaudeSession != claudeSession {
		if !ValidClaudeSession(cur.ClaudeSession) {
			return ClaudeRecord{}, fmt.Errorf("the binding of Claude session %s to handle %s in %s is not current; no session holds it", claudeSession, r.Me, r.Root)
		}
		return ClaudeRecord{}, fmt.Errorf("handle %s in %s is now held by Claude session %s; this session %s no longer carries that identity", r.Me, r.Root, cur.ClaudeSession, claudeSession)
	}
	return r, nil
}

// claudeHeldBy returns the record of the session that holds the handle of key,
// or a zero ClaudeRecord when no session does. A marker counts only when the
// session's record is unreleased and still names this handle, and a marker
// whose session has no record names no holder. A record that cannot be read is
// *ClaudeUnreadableHolderError: the session may still hold the handle.
func claudeHeldBy(dir, key string) (ClaudeRecord, error) {
	holder, err := claudeReadHolder(dir, key)
	if err != nil || holder == "" {
		return ClaudeRecord{}, err
	}
	path := claudeSessionPath(dir, holder)
	var r ClaudeRecord
	_, err = readStrictJSON(path, claudeLayout.maxBytes, ErrClaudeNone, &r)
	switch {
	case errors.Is(err, ErrClaudeNone):
		return ClaudeRecord{}, nil
	case err == nil && r.check() != nil:
		err = fmt.Errorf("invalid record: %v", r.check())
	case err == nil && r.ClaudeSession != holder:
		err = fmt.Errorf("the record names session %s", r.ClaudeSession)
	}
	if err != nil {
		return ClaudeRecord{}, &ClaudeUnreadableHolderError{ClaudeSession: holder, Path: path, Err: err}
	}
	if r.Released || currentMarkerKey(r.Root, r.RootID, r.Me) != key {
		return ClaudeRecord{}, nil
	}
	return r, nil
}

// readClaudeSessionRecord reads and validates the record of claudeSession and
// checks it belongs to configDir. A missing record is ErrClaudeNone.
func readClaudeSessionRecord(dir, claudeSession, configDir string) (ClaudeRecord, error) {
	var r ClaudeRecord
	if _, err := readStrictJSON(claudeSessionPath(dir, claudeSession), claudeLayout.maxBytes, ErrClaudeNone, &r); err != nil {
		return ClaudeRecord{}, err
	}
	if err := r.check(); err != nil {
		return ClaudeRecord{}, fmt.Errorf("the identity record of Claude session %s is invalid: %v", claudeSession, err)
	}
	if r.ClaudeSession != claudeSession {
		return ClaudeRecord{}, fmt.Errorf("the identity record of Claude session %s names session %s", claudeSession, r.ClaudeSession)
	}
	if resolvedPath(r.ConfigDir) != resolvedPath(configDir) {
		return ClaudeRecord{}, fmt.Errorf("the Claude session %s was bound under config directory %s, not %s", claudeSession, r.ConfigDir, configDir)
	}
	return r, nil
}

func (r ClaudeRecord) check() error {
	switch {
	case r.Schema != storeSchema:
		return fmt.Errorf("unknown schema %d", r.Schema)
	case !ValidClaudeSession(r.ClaudeSession):
		return fmt.Errorf("session %q is not a Claude session key", r.ClaudeSession)
	case !filepath.IsAbs(r.ConfigDir) || !filepath.IsAbs(r.Root) || !filepath.IsAbs(r.BaseRoot):
		return errors.New("the Claude config directory and both roots must be absolute")
	case strings.TrimSpace(r.Me) == "" || strings.TrimSpace(r.RootID) == "" || strings.TrimSpace(r.BaseRootID) == "":
		return errors.New("the handle and both root identity tokens are required")
	}
	return nil
}

// claudeReadHolder returns the session named by the holder marker of key, or
// "" when the marker is missing or names no valid session.
func claudeReadHolder(dir, key string) (string, error) {
	var cur claudeCurrentRecord
	if _, err := readStrictJSON(claudeCurrentPath(dir, key), claudeLayout.maxBytes, ErrClaudeNone, &cur); err != nil {
		if errors.Is(err, ErrClaudeNone) {
			return "", nil
		}
		return "", err
	}
	if !ValidClaudeSession(cur.ClaudeSession) {
		return "", nil
	}
	return cur.ClaudeSession, nil
}

// claudeWriteHolder makes session the holder of key; "" leaves the handle with
// no holder.
func claudeWriteHolder(dir, key, session string) error {
	return writeStrictJSON(dir, claudeLayout.name, filepath.Join("current", key+".json"), claudeCurrentRecord{Schema: storeSchema, ClaudeSession: session}, "record the holder of the handle")
}

// claudeClearHolder overwrites the holder marker of r's handle with an empty
// holder when it still names r's session; when the marker is missing or names
// another session it does nothing.
func claudeClearHolder(dir string, r ClaudeRecord) error {
	key := currentMarkerKey(r.Root, r.RootID, r.Me)
	holder, err := claudeReadHolder(dir, key)
	if err != nil || holder != r.ClaudeSession {
		return err
	}
	return claudeWriteHolder(dir, key, "")
}

func claudeSessionPath(dir, session string) string {
	return filepath.Join(dir, "sessions", session+".json")
}

func claudeCurrentPath(dir, key string) string {
	return filepath.Join(dir, "current", key+".json")
}
