package harnessidentity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// CodexRecord is the AMQ identity of Thread: the one coop exec put in the
// environment of the TUI it started on Thread, or the one coop join bound.
type CodexRecord struct {
	Schema     int    `json:"schema"`
	Thread     string `json:"thread"`
	CodexHome  string `json:"codex_home"`
	Root       string `json:"root"`
	BaseRoot   string `json:"base_root"`
	Session    string `json:"session,omitempty"`
	Me         string `json:"me"`
	RootID     string `json:"root_id"`
	BaseRootID string `json:"base_root_id"`
}

// CodexBinding is one interval during which a handle of a root carried a Codex
// thread. Bound is when coop exec or join gave the handle the thread; Revoked
// is when a later publication gave the handle another thread or gave the thread
// to another handle, or when the thread released it, and is zero while the
// binding holds. Uncertain marks an open binding that the thread record or the
// handle's current marker does not confirm.
type CodexBinding struct {
	Thread    string
	Me        string
	RootID    string
	Bound     time.Time
	Revoked   time.Time
	Uncertain bool
}

// ErrCodexNone means no AMQ identity is bound to the thread: AMQ never recorded
// one, or the thread released it.
var ErrCodexNone = errors.New("no AMQ identity is recorded for this Codex thread")

// CodexHomeMismatchError means a thread's identity belongs to another
// CODEX_HOME. RecordedHome is the home the operator must select to use it.
type CodexHomeMismatchError struct {
	Thread, RecordedHome, RequestedHome string
}

func (e *CodexHomeMismatchError) Error() string {
	return fmt.Sprintf("the Codex thread %s was recorded for CODEX_HOME %s, not %s; run amq launch with CODEX_HOME=%s", e.Thread, e.RecordedHome, e.RequestedHome, e.RecordedHome)
}

// CodexHeldError means another Codex thread that still runs holds the handle.
type CodexHeldError struct{ Thread string }

func (e *CodexHeldError) Error() string {
	return fmt.Sprintf("Codex thread %s holds this handle; release it there first", e.Thread)
}

// CodexUnreadableHolderError means the current marker of a handle names a
// thread whose identity record cannot be read, so whether that thread still
// holds the handle is unknown.
type CodexUnreadableHolderError struct {
	Thread, Path string
	Err          error
}

func (e *CodexUnreadableHolderError) Error() string {
	return fmt.Sprintf("the identity record %s of Codex thread %s, which holds this handle, cannot be read: %v", e.Path, e.Thread, e.Err)
}

func (e *CodexUnreadableHolderError) Unwrap() error { return e.Err }

var codexLayout = storeLayout{
	name:              "codex-threads",
	subdirs:           []string{"threads", "current", "bindings", "released"},
	maxBytes:          defaultMaxBytes,
	checkParentOnOpen: true,
}

type codexCurrentRecord struct {
	Schema int    `json:"schema"`
	Thread string `json:"thread"`
}

// codexBindingEvent is one publication (Bound set) or one release (Released
// set), kept under bindings/ apart from the thread's identity record so that a
// later publication of the same thread never rewrites an earlier binding or its
// time. A publication event carries no released field, so a reader that does
// not know release events reads it unchanged and skips a release event as
// damaged.
type codexBindingEvent struct {
	Schema   int    `json:"schema"`
	Thread   string `json:"thread"`
	Me       string `json:"me"`
	RootID   string `json:"root_id"`
	Bound    string `json:"bound,omitempty"`
	Released string `json:"released,omitempty"`
}

// ValidCodexThread reports whether id has the shape of a Codex thread id.
func ValidCodexThread(id string) bool { return lowercaseUUIDRe.MatchString(id) }

// CodexCurrentDir is the current/ directory of the store below home's AMQ home.
// It exists once any coop exec or join published a thread; a hook gate tests it
// before it starts amq.
func CodexCurrentDir(home string) string {
	return filepath.Join(amqhome.Under(home), codexLayout.name, "current")
}

// CodexThreadsDir is the threads/ directory of the store below home's AMQ home.
// It exists once any thread was bound; the Codex wait hook's gate tests it
// before it starts amq.
func CodexThreadsDir(home string) string {
	return filepath.Join(amqhome.Under(home), codexLayout.name, "threads")
}

// CodexPublish durably records r, then makes r.Thread the current thread of its
// (root identity, handle), under the store lock so the record and its current
// marker change together. Both writes are atomic and synced, and the store's
// directories are synced into their parents first, so a thread is current only
// after its record is durable. The newest publication for a handle wins; a
// caller publishes a launch's thread once.
func CodexPublish(r CodexRecord) error {
	r.Schema = storeSchema
	if err := r.check(); err != nil {
		return err
	}
	dir, err := openStoreDir(codexLayout, true)
	if err != nil {
		return err
	}
	return lock.WithExclusiveFileLock(filepath.Join(dir, ".lock"), func() error {
		if err := syncStoreDirs(dir, nil, true); err != nil {
			return err
		}
		return codexPublishLocked(dir, r)
	})
}

// CodexBind is CodexPublish guarded for a thread that claims a handle itself
// (amq coop join). Under the store lock it refuses with *CodexHeldError and
// writes nothing when another thread holds the handle and holderRuns reports
// that it still runs. A holder that no longer runs cannot release its handle,
// so r's thread replaces it, and the old record stays, so the old thread reads
// as no longer the holder and not as never bound. A thread that binds a
// different handle frees its old one. Binding the same thread to the same
// identity again changes nothing. replaced is the thread whose handle r's
// thread took, or "" when the handle had no other holder.
func CodexBind(r CodexRecord, holderRuns func(holder CodexRecord) bool) (replaced string, err error) {
	r.Schema = storeSchema
	if err := r.check(); err != nil {
		return "", err
	}
	dir, err := openStoreDir(codexLayout, true)
	if err != nil {
		return "", err
	}
	err = lock.WithExclusiveFileLock(filepath.Join(dir, ".lock"), func() error {
		if err := syncStoreDirs(dir, nil, true); err != nil {
			return err
		}
		holder, err := codexHeldBy(dir, r)
		if err != nil {
			return err
		}
		if holder.Thread != "" && holder.Thread != r.Thread {
			if holderRuns(holder) {
				return &CodexHeldError{Thread: holder.Thread}
			}
			replaced = holder.Thread
		}
		old, err := readCodexThread(dir, r.Thread)
		if err == nil && old == r && holder.Thread == r.Thread {
			return nil
		}
		if err == nil && currentMarkerKey(old.Root, old.RootID, old.Me) != currentMarkerKey(r.Root, r.RootID, r.Me) {
			// A thread bound to another handle gives that handle up. The marker
			// cannot be deleted safely, so it keeps no holder.
			if err := codexClearCurrent(dir, old); err != nil {
				return err
			}
		}
		return codexPublishLocked(dir, r)
	})
	if err != nil {
		return "", err
	}
	return replaced, nil
}

// CodexRelease gives up the thread's binding under the store lock. The record
// moves to released/, so CodexLookup of the thread returns ErrCodexNone, and
// the handle has no holder when the thread was its holder. It returns the
// record as it was, and freed false when another thread had taken the handle,
// which that thread keeps. A thread with no binding returns ErrCodexNone.
func CodexRelease(thread, codexHome string) (out CodexRecord, freed bool, err error) {
	if !ValidCodexThread(thread) {
		return CodexRecord{}, false, fmt.Errorf("CODEX_THREAD_ID %q is not a Codex thread id", thread)
	}
	dir, err := openStoreDir(codexLayout, false)
	if err != nil {
		return CodexRecord{}, false, err
	}
	if dir == "" {
		return CodexRecord{}, false, ErrCodexNone
	}
	err = lock.WithExclusiveFileLock(filepath.Join(dir, ".lock"), func() error {
		r, err := readCodexThreadOf(dir, thread, codexHome)
		if err != nil {
			return err
		}
		out = r
		// A store an earlier AMQ made has no released/ yet.
		if dir, err = openStoreDir(codexLayout, true); err != nil {
			return err
		}
		if err := syncStoreDirs(dir, nil, true); err != nil {
			return err
		}
		if err := captureLegacyCodexBinding(dir, thread); err != nil {
			return err
		}
		var cur codexCurrentRecord
		if err := readCodexCurrent(dir, r, &cur); err != nil && !errors.Is(err, ErrCodexNone) {
			return err
		}
		now := time.Now().UTC()
		// The record moves first: a crash after it leaves a marker that names a
		// thread with no record, which no reader counts as a holder.
		tomb := filepath.Join(dir, "released", fmt.Sprintf("%020d-%s.json", now.UnixNano(), thread))
		if err := os.Rename(filepath.Join(dir, "threads", thread+".json"), tomb); err != nil {
			return fmt.Errorf("release the Codex thread identity: %w", err)
		}
		for _, d := range []string{filepath.Join(dir, "threads"), filepath.Join(dir, "released")} {
			if err := fsq.SyncDir(d); err != nil {
				return fmt.Errorf("sync %s: %w", d, err)
			}
		}
		if cur.Thread == thread {
			if err := codexWriteCurrent(dir, r, ""); err != nil {
				return err
			}
			freed = true
		}
		return codexWriteEvent(dir, r, true, now)
	})
	if err != nil {
		return CodexRecord{}, false, err
	}
	return out, freed, nil
}

// CodexHolder returns the thread that holds handle me in the root at root with
// identity token rootID: the thread the handle's current marker names, when
// that thread's record still binds it to this handle. ok is false when no
// thread holds the handle.
func CodexHolder(root, rootID, me string) (thread string, ok bool, err error) {
	dir, err := openStoreDir(codexLayout, false)
	if err != nil || dir == "" {
		return "", false, err
	}
	holder, err := codexHeldBy(dir, CodexRecord{Root: root, RootID: rootID, Me: me})
	if err != nil || holder.Thread == "" {
		return "", false, err
	}
	return holder.Thread, true, nil
}

// CodexHolders is ClaudeHolders for the Codex threads that hold handle me.
func CodexHolders(rootID, me string) ([]CodexRecord, error) {
	dir, err := openStoreDir(codexLayout, false)
	if err != nil || dir == "" {
		return nil, err
	}
	names, err := os.ReadDir(filepath.Join(dir, "threads"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var out []CodexRecord
	for _, name := range names {
		thread, ok := strings.CutSuffix(name.Name(), ".json")
		if !ok || !ValidCodexThread(thread) {
			continue
		}
		r, err := readCodexThread(dir, thread)
		if err != nil && !errors.Is(err, ErrCodexNone) {
			return nil, err
		}
		if err != nil || r.Me != me || !fsq.SamePersistedTreeIdentity(r.RootID, rootID) {
			continue
		}
		holder, err := codexHeldBy(dir, r)
		if err != nil {
			return nil, err
		}
		if holder.Thread == r.Thread {
			out = append(out, holder)
		}
	}
	return out, nil
}

// CodexLookup returns the identity recorded for thread under codexHome. It
// returns ErrCodexNone when AMQ never recorded one or the thread released it,
// and an error when a record exists but is damaged, belongs to another
// CODEX_HOME, or was revoked by a later coop exec or join for the same handle.
func CodexLookup(thread, codexHome string) (CodexRecord, error) {
	if !ValidCodexThread(thread) {
		return CodexRecord{}, fmt.Errorf("CODEX_THREAD_ID %q is not a Codex thread id", thread)
	}
	dir, err := openStoreDir(codexLayout, false)
	if err != nil {
		return CodexRecord{}, err
	}
	if dir == "" {
		return CodexRecord{}, ErrCodexNone
	}
	r, err := readCodexThreadOf(dir, thread, codexHome)
	if err != nil {
		return CodexRecord{}, err
	}
	var cur codexCurrentRecord
	if err := readCodexCurrent(dir, r, &cur); err != nil {
		if errors.Is(err, ErrCodexNone) {
			return CodexRecord{}, fmt.Errorf("the Codex thread %s has an identity record but no current-thread record for %s", thread, r.Me)
		}
		return CodexRecord{}, err
	}
	if cur.Thread != thread {
		if !ValidCodexThread(cur.Thread) {
			return CodexRecord{}, fmt.Errorf("the binding of Codex thread %s to handle %s in %s is not current; no thread holds it", thread, r.Me, r.Root)
		}
		return CodexRecord{}, fmt.Errorf("handle %s in %s is now held by Codex thread %s; this thread %s no longer carries that identity", r.Me, r.Root, cur.Thread, thread)
	}
	return r, nil
}

// CodexBindings replays the publication and release history into bindings. It
// never creates the store; a missing store lists nothing, and a damaged event
// is skipped. A thread recorded before the history existed is listed only while
// its handle's current marker still names it, since its binding time is unknown.
func CodexBindings() ([]CodexBinding, error) {
	dir, err := openStoreDir(codexLayout, false)
	if err != nil || dir == "" {
		return nil, err
	}
	names, err := os.ReadDir(filepath.Join(dir, "bindings"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	type event struct {
		codexBindingEvent
		at time.Time
	}
	var events []event
	for _, name := range names {
		var e codexBindingEvent
		if !strings.HasSuffix(name.Name(), ".json") {
			continue
		}
		if _, err := readStrictJSON(filepath.Join(dir, "bindings", name.Name()), codexLayout.maxBytes, ErrCodexNone, &e); err != nil ||
			e.Schema != storeSchema || !ValidCodexThread(e.Thread) || strings.TrimSpace(e.Me) == "" || strings.TrimSpace(e.RootID) == "" {
			continue
		}
		if (e.Bound == "") == (e.Released == "") {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, e.Bound+e.Released)
		if err != nil {
			continue
		}
		events = append(events, event{codexBindingEvent: e, at: at})
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].at.Before(events[j].at) })
	key := func(rootID, me string) string { return fsq.PersistedTreeKey("", rootID) + "\x00" + me }
	var out []CodexBinding
	open := map[string]int{}
	owner := map[string]string{}
	closeOpen := func(k string, at time.Time) {
		if i, ok := open[k]; ok {
			out[i].Revoked = at
			delete(owner, out[i].Thread)
			delete(open, k)
		}
	}
	for _, e := range events {
		k := key(e.RootID, e.Me)
		if e.Released != "" {
			if i, ok := open[k]; ok && out[i].Thread == e.Thread {
				closeOpen(k, e.at)
			}
			continue
		}
		if i, ok := open[k]; ok && out[i].Thread == e.Thread {
			continue
		}
		closeOpen(k, e.at)
		if other, ok := owner[e.Thread]; ok {
			closeOpen(other, e.at)
		}
		open[k] = len(out)
		owner[e.Thread] = k
		out = append(out, CodexBinding{Thread: e.Thread, Me: e.Me, RootID: e.RootID, Bound: e.at})
	}
	for _, i := range open {
		out[i].Uncertain = !codexConfirmed(dir, out[i].Thread, out[i].RootID, out[i].Me)
	}
	threads, err := os.ReadDir(filepath.Join(dir, "threads"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, name := range threads {
		thread, ok := strings.CutSuffix(name.Name(), ".json")
		if !ok || !ValidCodexThread(thread) {
			continue
		}
		if _, known := owner[thread]; known || codexHistoryNames(out, thread) {
			continue
		}
		var r CodexRecord
		if _, err := readStrictJSON(filepath.Join(dir, "threads", name.Name()), codexLayout.maxBytes, ErrCodexNone, &r); err != nil || r.check() != nil || r.Thread != thread {
			continue
		}
		if codexConfirmed(dir, thread, r.RootID, r.Me) {
			out = append(out, CodexBinding{Thread: thread, Me: r.Me, RootID: r.RootID})
		}
	}
	return out, nil
}

// codexPublishLocked writes r's record, makes r.Thread the current thread of
// its handle, and records the binding event. The caller holds the store lock
// and has synced the store's directories.
func codexPublishLocked(dir string, r CodexRecord) error {
	// A binding recorded before the history existed has no event. Save the ones
	// this publication replaces first: the handle's current thread and the
	// thread's current handle, so both stay listed as revoked at this
	// publication's time.
	var prior codexCurrentRecord
	if readCodexCurrent(dir, r, &prior) == nil && ValidCodexThread(prior.Thread) {
		if err := captureLegacyCodexBinding(dir, prior.Thread); err != nil {
			return err
		}
	}
	if err := captureLegacyCodexBinding(dir, r.Thread); err != nil {
		return err
	}
	if err := writeStrictJSON(dir, codexLayout.name, filepath.Join("threads", r.Thread+".json"), r, "record the Codex thread identity"); err != nil {
		return err
	}
	if err := codexWriteCurrent(dir, r, r.Thread); err != nil {
		return err
	}
	return codexWriteEvent(dir, r, false, time.Now().UTC())
}

// codexHeldBy returns the record of the thread that holds r's handle, or a zero
// CodexRecord when no thread does. A marker counts only when the thread's
// record still names this handle of this root, since CodexPublish leaves the
// marker of a thread's earlier handle in place, and a marker whose thread has
// no record names no holder. A record that cannot be read is
// *CodexUnreadableHolderError: the thread may still hold the handle.
func codexHeldBy(dir string, r CodexRecord) (CodexRecord, error) {
	var cur codexCurrentRecord
	if err := readCodexCurrent(dir, r, &cur); err != nil {
		if errors.Is(err, ErrCodexNone) {
			return CodexRecord{}, nil
		}
		return CodexRecord{}, err
	}
	if !ValidCodexThread(cur.Thread) {
		return CodexRecord{}, nil
	}
	holder, err := readCodexThread(dir, cur.Thread)
	switch {
	case errors.Is(err, ErrCodexNone):
		return CodexRecord{}, nil
	case err != nil:
		return CodexRecord{}, &CodexUnreadableHolderError{Thread: cur.Thread, Path: filepath.Join(dir, "threads", cur.Thread+".json"), Err: err}
	case currentMarkerKey(holder.Root, holder.RootID, holder.Me) != currentMarkerKey(r.Root, r.RootID, r.Me):
		return CodexRecord{}, nil
	}
	return holder, nil
}

func readCodexThread(dir, thread string) (CodexRecord, error) {
	var r CodexRecord
	if _, err := readStrictJSON(filepath.Join(dir, "threads", thread+".json"), codexLayout.maxBytes, ErrCodexNone, &r); err != nil {
		return CodexRecord{}, err
	}
	if err := r.check(); err != nil {
		return CodexRecord{}, fmt.Errorf("the identity record %s of Codex thread %s is invalid: %v", filepath.Join(dir, "threads", thread+".json"), thread, err)
	}
	if r.Thread != thread {
		return CodexRecord{}, fmt.Errorf("the identity record %s of Codex thread %s names thread %s", filepath.Join(dir, "threads", thread+".json"), thread, r.Thread)
	}
	return r, nil
}

func readCodexThreadOf(dir, thread, codexHome string) (CodexRecord, error) {
	r, err := readCodexThread(dir, thread)
	if err != nil {
		return CodexRecord{}, err
	}
	if resolvedPath(r.CodexHome) != resolvedPath(codexHome) {
		return CodexRecord{}, &CodexHomeMismatchError{Thread: thread, RecordedHome: r.CodexHome, RequestedHome: codexHome}
	}
	return r, nil
}

// codexWriteCurrent makes thread the current thread of r's handle; "" leaves
// the handle with no holder.
func codexWriteCurrent(dir string, r CodexRecord, thread string) error {
	return writeStrictJSON(dir, codexLayout.name, filepath.Join("current", currentMarkerKey(r.Root, r.RootID, r.Me)+".json"), codexCurrentRecord{Schema: storeSchema, Thread: thread}, "record the current Codex thread")
}

// codexClearCurrent leaves r's handle with no holder when its marker still
// names r's thread; when the marker is missing or names another thread it does
// nothing.
func codexClearCurrent(dir string, r CodexRecord) error {
	var cur codexCurrentRecord
	if err := readCodexCurrent(dir, r, &cur); err != nil {
		if errors.Is(err, ErrCodexNone) {
			return nil
		}
		return err
	}
	if cur.Thread != r.Thread {
		return nil
	}
	return codexWriteCurrent(dir, r, "")
}

func codexWriteEvent(dir string, r CodexRecord, released bool, at time.Time) error {
	e := codexBindingEvent{Schema: storeSchema, Thread: r.Thread, Me: r.Me, RootID: r.RootID}
	if released {
		e.Released = at.Format(time.RFC3339Nano)
	} else {
		e.Bound = at.Format(time.RFC3339Nano)
	}
	return writeStrictJSON(dir, codexLayout.name, filepath.Join("bindings", fmt.Sprintf("%020d-%s.json", at.UnixNano(), e.Thread)), e, "record the Codex thread binding")
}

// captureLegacyCodexBinding writes a binding event for thread when its identity
// record and its handle's current marker still bind it and the history has no
// event for it. The record's write time is when that binding began. The caller
// holds the store lock.
func captureLegacyCodexBinding(dir, thread string) error {
	names, err := os.ReadDir(filepath.Join(dir, "bindings"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, name := range names {
		if strings.HasSuffix(name.Name(), "-"+thread+".json") {
			return nil
		}
	}
	path := filepath.Join(dir, "threads", thread+".json")
	var r CodexRecord
	if _, err := readStrictJSON(path, codexLayout.maxBytes, ErrCodexNone, &r); err != nil || r.check() != nil || r.Thread != thread || !codexConfirmed(dir, thread, r.RootID, r.Me) {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	return codexWriteEvent(dir, r, false, info.ModTime().UTC())
}

func codexHistoryNames(bindings []CodexBinding, thread string) bool {
	for _, b := range bindings {
		if b.Thread == thread {
			return true
		}
	}
	return false
}

func codexConfirmed(dir, thread, rootID, me string) bool {
	var r CodexRecord
	if _, err := readStrictJSON(filepath.Join(dir, "threads", thread+".json"), codexLayout.maxBytes, ErrCodexNone, &r); err != nil ||
		r.check() != nil || r.Thread != thread || !fsq.SamePersistedTreeIdentity(r.RootID, rootID) || r.Me != me {
		return false
	}
	var cur codexCurrentRecord
	return readCodexCurrent(dir, r, &cur) == nil && cur.Thread == thread
}

func (r CodexRecord) check() error {
	switch {
	case r.Schema != storeSchema:
		return fmt.Errorf("unknown schema %d", r.Schema)
	case !ValidCodexThread(r.Thread):
		return fmt.Errorf("thread %q is not a Codex thread id", r.Thread)
	case !filepath.IsAbs(r.CodexHome) || !filepath.IsAbs(r.Root) || !filepath.IsAbs(r.BaseRoot):
		return errors.New("CODEX_HOME and both roots must be absolute")
	case strings.TrimSpace(r.Me) == "" || strings.TrimSpace(r.RootID) == "" || strings.TrimSpace(r.BaseRootID) == "":
		return errors.New("the handle and both root identity tokens are required")
	}
	return nil
}

// readCodexCurrent reads the current-thread record of r's handle, or the one an
// earlier AMQ named by the raw root token while no record has the new name.
func readCodexCurrent(dir string, r CodexRecord, cur *codexCurrentRecord) error {
	_, err := readStrictJSON(filepath.Join(dir, "current", currentMarkerKey(r.Root, r.RootID, r.Me)+".json"), codexLayout.maxBytes, ErrCodexNone, cur)
	if !errors.Is(err, ErrCodexNone) {
		return err
	}
	_, err = readStrictJSON(filepath.Join(dir, "current", legacyCurrentMarkerKey(r.RootID, r.Me)+".json"), codexLayout.maxBytes, ErrCodexNone, cur)
	return err
}
