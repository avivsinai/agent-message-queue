package agyidentity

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
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

// BindingRecord records the AMQ seat identity bound to one agy conversation.
// It is written when an authenticated, pinned agy seat runs AMQ inside an agy
// session that exposes ANTIGRAVITY_CONVERSATION_ID.
type BindingRecord struct {
	Schema         int    `json:"schema"`
	ConversationID string `json:"conversation_id"`
	AppDataDir     string `json:"app_data_dir"`
	SessionFile    string `json:"session_file,omitempty"`
	Root           string `json:"root"`
	BaseRoot       string `json:"base_root"`
	Session        string `json:"session,omitempty"`
	Me             string `json:"me"`
	RootID         string `json:"root_id"`
	BaseRootID     string `json:"base_root_id"`
}

// Binding is one recorded agy conversation binding with its transition state.
type Binding struct {
	BindingRecord
	Bound     time.Time
	Revoked   time.Time
	Uncertain bool
}

// ErrNone reports an absent record in the agy conversation binding store.
var ErrNone = errors.New("no agy conversation binding recorded")

const (
	bindingSchema        = 1
	bindingStoreName     = "agy-conversations"
	maxBindingBytes      = 8192
	maxSessionFileLength = 4096
)

var conversationIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidConversationID reports whether id is a lowercase UUID conversation id.
func ValidConversationID(id string) bool {
	return conversationIDRe.MatchString(id)
}

// TranscriptPath returns the canonical transcript.jsonl location for id under
// appDataDir, or "" when inputs are invalid.
func TranscriptPath(appDataDir, conversationID string) string {
	dir := strings.TrimSpace(appDataDir)
	if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || !ValidConversationID(conversationID) {
		return ""
	}
	p := filepath.Join(dir, "brain", conversationID, ".system_generated", "logs", "transcript.jsonl")
	if len(p) > maxSessionFileLength {
		return ""
	}
	return p
}

// PublishBinding durably records r and makes r.ConversationID the current
// conversation of its (canonical root, root identity, handle). Publication
// commits conversations/<id>.json, an authoritative transition event under
// bindings/, and current/<key>.json (naming that event file) so a retry after
// an interruption between any two steps recovers cleanly while the identical-
// current common path stays O(1) without scanning lifetime history. A
// conversation that has already been superseded—or an unfinished record with
// no ordering evidence after another conversation already became current—never
// replaces the current conversation. Unreadable store directories, records,
// transition files, or current markers fail closed without mutation.
func PublishBinding(r BindingRecord) error {
	r.Schema = bindingSchema
	if err := r.check(); err != nil {
		return err
	}
	dir, err := bindingStoreDir(false)
	if err == nil && dir != "" {
		if existing, _, err := readConversationRecord(dir, r.ConversationID); err == nil && existing == r {
			var cur currentBinding
			if err := readCurrentBinding(dir, r.Root, r.RootID, r.Me, &cur); err == nil && cur.ConversationID == r.ConversationID && cur.EventFile != "" {
				if e, err := readBindingEventFile(dir, cur.EventFile); err == nil &&
					e.ConversationID == r.ConversationID && e.Me == r.Me && sameSeatRoot(e.Root, e.RootID, r.Root, r.RootID) {
					return nil
				}
			}
		}
	}
	dir, err = bindingStoreDir(true)
	if err != nil {
		return err
	}
	return lock.WithExclusiveFileLock(filepath.Join(dir, ".lock"), func() error {
		for _, d := range []string{
			filepath.Dir(dir),
			dir,
			filepath.Join(dir, "conversations"),
			filepath.Join(dir, "current"),
			filepath.Join(dir, "bindings"),
		} {
			if err := fsq.SyncDir(d); err != nil {
				return fmt.Errorf("sync %s: %w", d, err)
			}
		}
		var cur currentBinding
		curErr := readCurrentBinding(dir, r.Root, r.RootID, r.Me, &cur)
		if curErr != nil && !errors.Is(curErr, ErrNone) {
			// Preserve uncertain/unreadable current state rather than overwriting it.
			return fmt.Errorf("current agy conversation marker unreadable: %w", curErr)
		}
		curID := ""
		if curErr == nil {
			curID = cur.ConversationID
		}
		existing, existingSupersedes, existErr := readConversationRecord(dir, r.ConversationID)
		if existErr != nil && !errors.Is(existErr, ErrNone) {
			return fmt.Errorf("existing agy conversation record unreadable: %w", existErr)
		}
		hasExisting := existErr == nil
		if hasExisting && (existing.Me != r.Me || !sameSeatRoot(existing.Root, existing.RootID, r.Root, r.RootID)) {
			// A conversation already recorded for another seat must not be reassigned.
			return nil
		}

		events, err := readBindingEvents(dir)
		if err != nil {
			return fmt.Errorf("agy conversation transition log unreadable: %w", err)
		}
		eventFile, superseded, openID := bindingEventState(events, r)
		if superseded {
			// A previously committed conversation superseded by another conversation
			// (or bound to a different seat) must not reclaim current.
			return nil
		}
		hasEvent := eventFile != ""
		if hasExisting && !hasEvent && curID != r.ConversationID {
			// Recover an unfinished publication only when the durable predecessor
			// recorded with the first write still matches the active conversation.
			if curID != existingSupersedes || (openID != "" && openID != existingSupersedes) {
				return nil
			}
		}

		supersedes := curID
		if hasExisting {
			supersedes = existingSupersedes
		}
		if !hasExisting || existing != r {
			raw, err := json.Marshal(storedBindingRecord{BindingRecord: r, Supersedes: supersedes})
			if err != nil {
				return err
			}
			if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(bindingStoreName, "conversations", r.ConversationID+".json"), append(raw, '\n'), 0o600); err != nil {
				return fmt.Errorf("record agy conversation binding: %w", err)
			}
		}
		if !hasEvent {
			at := time.Now().UTC()
			if len(events) > 0 && !at.After(events[len(events)-1].at) {
				at = events[len(events)-1].at.Add(time.Nanosecond)
			}
			eventFile, err = writeBindingEvent(dir, r, at)
			if err != nil {
				return err
			}
		}
		if curErr == nil && cur.ConversationID == r.ConversationID && cur.EventFile == eventFile {
			return nil
		}
		curRaw, err := json.Marshal(currentBinding{Schema: bindingSchema, ConversationID: r.ConversationID, EventFile: eventFile})
		if err != nil {
			return err
		}
		if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(bindingStoreName, "current", currentBindingKey(r.Root, r.RootID, r.Me)+".json"), append(curRaw, '\n'), 0o600); err != nil {
			return fmt.Errorf("record current agy conversation: %w", err)
		}
		return nil
	})
}

// Bindings returns every valid recorded agy conversation binding with its
// authoritative transition state. It never creates the store; a missing store
// returns nil. An unreadable current marker or unfinished publication lacking
// its transition event leaves the binding uncertain rather than inferring
// revocation from file timestamps.
func Bindings() ([]Binding, error) {
	dir, err := bindingStoreDir(false)
	if err != nil || dir == "" {
		return nil, err
	}
	events, err := readBindingEvents(dir)
	if err != nil {
		return nil, err
	}

	var out []Binding
	open := map[string]int{}
	owner := map[string]string{}
	closeOpen := func(k string, at time.Time) {
		if i, ok := open[k]; ok {
			out[i].Revoked = at
			delete(owner, out[i].ConversationID)
			delete(open, k)
		}
	}
	for _, e := range events {
		k := seatKey(e.Root, e.RootID, e.Me)
		if i, ok := open[k]; ok && out[i].ConversationID == e.ConversationID {
			continue
		}
		closeOpen(k, e.at)
		if other, ok := owner[e.ConversationID]; ok {
			closeOpen(other, e.at)
		}
		rec, _, recErr := readConversationRecord(dir, e.ConversationID)
		b := Binding{
			BindingRecord: BindingRecord{
				Schema:         bindingSchema,
				ConversationID: e.ConversationID,
				Root:           e.Root,
				Me:             e.Me,
				RootID:         e.RootID,
			},
			Bound: e.at,
		}
		if recErr == nil && rec.Me == e.Me && sameSeatRoot(rec.Root, rec.RootID, e.Root, e.RootID) {
			b.BindingRecord = rec
			b.SessionFile = verifiedSessionFile(rec)
		}
		open[k] = len(out)
		owner[e.ConversationID] = k
		out = append(out, b)
	}
	for _, i := range open {
		out[i].Uncertain = !confirmedBinding(dir, out[i].ConversationID, out[i].Root, out[i].RootID, out[i].Me)
	}

	// Include any conversation record lacking a transition event as uncertain
	// (unfinished publication) without guessing revocation.
	convEntries, err := os.ReadDir(filepath.Join(dir, "conversations"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	seen := map[string]bool{}
	for _, b := range out {
		seen[b.ConversationID] = true
	}
	for _, entry := range convEntries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !ValidConversationID(id) || seen[id] {
			continue
		}
		rec, _, err := readConversationRecord(dir, id)
		if err != nil {
			continue
		}
		rec.SessionFile = verifiedSessionFile(rec)
		out = append(out, Binding{
			BindingRecord: rec,
			Uncertain:     true,
		})
	}
	return out, nil
}

// CurrentBinding reads one conversation directly and returns it only when it
// is the current, certain binding of the named seat and root. It creates
// nothing and never treats a stale or unfinished publication as current.
func CurrentBinding(root, rootID, me, conversationID string) (BindingRecord, bool, error) {
	dir, err := bindingStoreDir(false)
	if err != nil || dir == "" {
		return BindingRecord{}, false, err
	}
	rec, _, err := readConversationRecord(dir, conversationID)
	if errors.Is(err, ErrNone) {
		return BindingRecord{}, false, nil
	}
	if err != nil {
		return BindingRecord{}, false, err
	}
	if !sameSeatRoot(rec.Root, rec.RootID, root, rootID) || rec.Me != me ||
		!confirmedBinding(dir, conversationID, root, rootID, me) {
		return BindingRecord{}, false, nil
	}
	return rec, true, nil
}

type storedBindingRecord struct {
	BindingRecord
	Supersedes string `json:"supersedes,omitempty"`
}

type currentBinding struct {
	Schema         int    `json:"schema"`
	ConversationID string `json:"conversation_id"`
	EventFile      string `json:"event_file,omitempty"`
}

type bindingEvent struct {
	Schema         int    `json:"schema"`
	ConversationID string `json:"conversation_id"`
	Root           string `json:"root"`
	Me             string `json:"me"`
	RootID         string `json:"root_id"`
	Bound          string `json:"bound"`
}

type parsedBindingEvent struct {
	bindingEvent
	at   time.Time
	name string
}

func (r BindingRecord) check() error {
	wantTranscript := TranscriptPath(r.AppDataDir, r.ConversationID)
	switch {
	case r.Schema != bindingSchema:
		return fmt.Errorf("unknown schema %d", r.Schema)
	case !ValidConversationID(r.ConversationID):
		return errors.New("conversation_id must be a lowercase UUID")
	case !filepath.IsAbs(r.AppDataDir) || filepath.Clean(r.AppDataDir) != r.AppDataDir || wantTranscript == "":
		return errors.New("app_data_dir must be a clean absolute path")
	case r.SessionFile != "" && r.SessionFile != wantTranscript:
		return errors.New("session_file must match the canonical transcript path for app_data_dir and conversation_id")
	case !filepath.IsAbs(r.Root) || filepath.Clean(r.Root) != r.Root || !filepath.IsAbs(r.BaseRoot) || filepath.Clean(r.BaseRoot) != r.BaseRoot:
		return errors.New("both roots must be clean absolute paths")
	case fsq.ValidateHandle(r.Me) != nil:
		return errors.New("handle is invalid")
	case strings.TrimSpace(r.RootID) == "" || strings.TrimSpace(r.BaseRootID) == "":
		return errors.New("both root identity tokens are required")
	}
	return nil
}

// verifiedSessionFile re-validates that rec's session file is the canonical
// transcript path for (rec.AppDataDir, rec.ConversationID) with no symlinks.
func verifiedSessionFile(rec BindingRecord) string {
	want := TranscriptPath(rec.AppDataDir, rec.ConversationID)
	if want == "" {
		return ""
	}
	if rec.SessionFile != "" && rec.SessionFile != want {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(want)
	if err != nil || resolved != want {
		return ""
	}
	info, err := os.Lstat(want)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return want
}

func seatKey(root, rootID, me string) string {
	return fsq.PersistedTreeKey(filepath.Clean(root), rootID) + "\x00" + me
}

func sameSeatRoot(rootA, rootIDA, rootB, rootIDB string) bool {
	return filepath.Clean(rootA) == filepath.Clean(rootB) && fsq.SamePersistedTreeIdentity(rootIDA, rootIDB)
}

func readBindingEventFile(dir, name string) (parsedBindingEvent, error) {
	if name == "" || filepath.Base(name) != name || !strings.HasSuffix(name, ".json") {
		return parsedBindingEvent{}, fmt.Errorf("invalid agy binding transition filename %q", name)
	}
	var e bindingEvent
	path := filepath.Join(dir, "bindings", name)
	if err := readStrict(path, &e); err != nil {
		return parsedBindingEvent{}, err
	}
	if e.Schema != bindingSchema || !ValidConversationID(e.ConversationID) ||
		!filepath.IsAbs(e.Root) || filepath.Clean(e.Root) != e.Root ||
		fsq.ValidateHandle(e.Me) != nil || strings.TrimSpace(e.RootID) == "" || e.Bound == "" {
		return parsedBindingEvent{}, fmt.Errorf("invalid agy binding transition %s", name)
	}
	at, err := time.Parse(time.RFC3339Nano, e.Bound)
	if err != nil {
		return parsedBindingEvent{}, fmt.Errorf("invalid agy binding transition timestamp %s: %w", name, err)
	}
	return parsedBindingEvent{bindingEvent: e, at: at, name: name}, nil
}

func readBindingEvents(dir string) ([]parsedBindingEvent, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "bindings"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var events []parsedBindingEvent
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		e, err := readBindingEventFile(dir, entry.Name())
		if err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	sort.SliceStable(events, func(i, j int) bool {
		if !events[i].at.Equal(events[j].at) {
			return events[i].at.Before(events[j].at)
		}
		return events[i].name < events[j].name
	})
	return events, nil
}

// bindingEventState replays transition events to distinguish:
//   - active authoritative transition for r's seat (eventFile != "", superseded=false)
//   - a conversation superseded by another or bound to a different seat (superseded=true)
//   - an uncommitted/unfinished publication (eventFile == "", superseded=false),
//     returning openID as the conversation currently open for r's seat (or "").
func bindingEventState(events []parsedBindingEvent, r BindingRecord) (eventFile string, superseded bool, openID string) {
	target := seatKey(r.Root, r.RootID, r.Me)
	open := map[string]string{}
	openFile := map[string]string{}
	owner := map[string]string{}
	seenConv := false
	for _, e := range events {
		k := seatKey(e.Root, e.RootID, e.Me)
		if e.ConversationID == r.ConversationID {
			seenConv = true
		}
		if open[k] == e.ConversationID {
			continue
		}
		if prev, ok := open[k]; ok {
			delete(owner, prev)
			delete(open, k)
			delete(openFile, k)
		}
		if other, ok := owner[e.ConversationID]; ok {
			delete(open, other)
			delete(openFile, other)
			delete(owner, e.ConversationID)
		}
		open[k] = e.ConversationID
		openFile[k] = e.name
		owner[e.ConversationID] = k
	}
	openID = open[target]
	if !seenConv {
		return "", false, openID
	}
	if openID == r.ConversationID {
		return openFile[target], false, openID
	}
	return "", true, openID
}

func confirmedBinding(dir, convID, root, rootID, me string) bool {
	rec, _, err := readConversationRecord(dir, convID)
	if err != nil || !sameSeatRoot(rec.Root, rec.RootID, root, rootID) || rec.Me != me {
		return false
	}
	var cur currentBinding
	return readCurrentBinding(dir, rec.Root, rec.RootID, rec.Me, &cur) == nil && cur.ConversationID == convID
}

func writeBindingEvent(dir string, r BindingRecord, at time.Time) (string, error) {
	e := bindingEvent{
		Schema:         bindingSchema,
		ConversationID: r.ConversationID,
		Root:           filepath.Clean(r.Root),
		Me:             r.Me,
		RootID:         r.RootID,
		Bound:          at.Format(time.RFC3339Nano),
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("%020d-%s.json", at.UnixNano(), r.ConversationID)
	if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(bindingStoreName, "bindings", name), append(raw, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("record agy conversation binding event: %w", err)
	}
	return name, nil
}

func bindingStoreDir(create bool) (string, error) {
	amqDir, err := amqhome.Dir()
	if create {
		amqDir, err = amqhome.EnsureDir()
	}
	if err != nil {
		return "", err
	}
	store := filepath.Join(amqDir, bindingStoreName)
	for _, cur := range []string{
		filepath.Dir(store),
		store,
		filepath.Join(store, "conversations"),
		filepath.Join(store, "current"),
		filepath.Join(store, "bindings"),
	} {
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			if !create {
				if cur == filepath.Dir(store) || cur == store {
					return "", nil
				}
				continue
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
		if runtime.GOOS != "windows" {
			if err := ownedfile.ValidatePathOwnership("agy conversation directory", cur, fi); err != nil {
				return "", err
			}
			if fi.Mode().Perm() != 0o700 {
				return "", fmt.Errorf("%s must be a private writable 0700 directory (got %04o); refusing", cur, fi.Mode().Perm())
			}
		}
	}
	return store, nil
}

func currentBindingKey(root, rootID, handle string) string {
	sum := sha256.Sum256([]byte(fsq.PersistedTreeKey(root, rootID) + "\x00" + handle))
	return hex.EncodeToString(sum[:16])
}

func readConversationRecord(dir, convID string) (BindingRecord, string, error) {
	var stored storedBindingRecord
	if !ValidConversationID(convID) {
		return BindingRecord{}, "", ErrNone
	}
	path := filepath.Join(dir, "conversations", convID+".json")
	if err := readStrict(path, &stored); err != nil {
		return BindingRecord{}, "", err
	}
	if err := stored.check(); err != nil {
		return BindingRecord{}, "", fmt.Errorf("invalid agy conversation record %s: %w", convID, err)
	}
	if stored.ConversationID != convID {
		return BindingRecord{}, "", fmt.Errorf("agy conversation record %s names %s", convID, stored.ConversationID)
	}
	if stored.Supersedes != "" && !ValidConversationID(stored.Supersedes) {
		return BindingRecord{}, "", fmt.Errorf("agy conversation record %s has invalid supersedes %q", convID, stored.Supersedes)
	}
	return stored.BindingRecord, stored.Supersedes, nil
}

func readCurrentBinding(dir, root, rootID, handle string, out *currentBinding) error {
	path := filepath.Join(dir, "current", currentBindingKey(root, rootID, handle)+".json")
	if err := readStrict(path, out); err != nil {
		return err
	}
	if out.Schema != bindingSchema || !ValidConversationID(out.ConversationID) ||
		(out.EventFile != "" && (filepath.Base(out.EventFile) != out.EventFile || !strings.HasSuffix(out.EventFile, ".json"))) {
		return errors.New("invalid current agy binding marker")
	}
	return nil
}

// readStrict decodes a small regular 0600 file at path into v without
// following a symlink, refusing unknown JSON fields.
func readStrict(path string, v any) error {
	f, fi, err := fsq.OpenRegularNoFollowBounded(path, maxBindingBytes)
	if errors.Is(err, os.ErrNotExist) {
		return ErrNone
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if fi.Mode().Perm() != 0o600 {
		return fmt.Errorf("%s is not a small regular 0600 file; refusing", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBindingBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxBindingBytes {
		return fmt.Errorf("%s exceeds %d bytes", path, maxBindingBytes)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
