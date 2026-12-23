package harnessidentity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// AgyBindingRecord records the AMQ seat identity bound to one agy conversation.
type AgyBindingRecord struct {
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

// AgyBinding is one recorded agy conversation binding with its transition state.
type AgyBinding struct {
	AgyBindingRecord
	Bound     time.Time
	Revoked   time.Time
	Uncertain bool
}

// errAgyNone reports an absent record in the agy conversation binding store.
var errAgyNone = errors.New("no agy conversation binding recorded")

const maxAgySessionFileLength = 4096

var agyLayout = storeLayout{
	name:                "agy-conversations",
	subdirs:             []string{"conversations", "current", "bindings"},
	maxBytes:            8192,
	requirePrivateOwner: true,
	dirLabel:            "agy conversation directory",
	checkParentOnOpen:   true,
	continueMissingSub:  true,
}

type agyStoredBindingRecord struct {
	AgyBindingRecord
	Supersedes string `json:"supersedes,omitempty"`
}

type agyCurrentBinding struct {
	Schema         int    `json:"schema"`
	ConversationID string `json:"conversation_id"`
	EventFile      string `json:"event_file,omitempty"`
}

type agyBindingEvent struct {
	Schema         int    `json:"schema"`
	ConversationID string `json:"conversation_id"`
	Root           string `json:"root"`
	Me             string `json:"me"`
	RootID         string `json:"root_id"`
	Bound          string `json:"bound"`
}

type parsedAgyBindingEvent struct {
	agyBindingEvent
	at   time.Time
	name string
}

// ValidAgyConversationID reports whether id is a lowercase UUID conversation id.
func ValidAgyConversationID(id string) bool { return lowercaseUUIDRe.MatchString(id) }

// AgyTranscriptPath returns the canonical transcript.jsonl location for id
// under appDataDir, or "" when inputs are invalid.
func AgyTranscriptPath(appDataDir, conversationID string) string {
	dir := strings.TrimSpace(appDataDir)
	if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || !ValidAgyConversationID(conversationID) {
		return ""
	}
	p := filepath.Join(dir, "brain", conversationID, ".system_generated", "logs", "transcript.jsonl")
	if len(p) > maxAgySessionFileLength {
		return ""
	}
	return p
}

// AgyPublishBinding durably records r and makes r.ConversationID the current
// conversation of its (canonical root, root identity, handle). Publication
// commits conversations/<id>.json, an authoritative transition event under
// bindings/, and current/<key>.json (naming that event file) so a retry after
// an interruption between any two steps recovers cleanly while the identical-
// current common path stays O(1) without scanning lifetime history. A
// conversation that has already been superseded—or an unfinished record with
// no ordering evidence after another conversation already became current—never
// replaces the current conversation. Unreadable store directories, records,
// transition files, or current markers fail closed without mutation.
func AgyPublishBinding(r AgyBindingRecord) error {
	r.Schema = storeSchema
	if err := r.check(); err != nil {
		return err
	}
	dir, err := openStoreDir(agyLayout, false)
	if err == nil && dir != "" {
		if existing, _, err := readAgyConversationRecord(dir, r.ConversationID); err == nil && existing == r {
			var cur agyCurrentBinding
			if err := readAgyCurrentBinding(dir, r.Root, r.RootID, r.Me, &cur); err == nil && cur.ConversationID == r.ConversationID && cur.EventFile != "" {
				if e, err := readAgyBindingEventFile(dir, cur.EventFile); err == nil &&
					e.ConversationID == r.ConversationID && e.Me == r.Me && sameAgySeatRoot(e.Root, e.RootID, r.Root, r.RootID) {
					return nil
				}
			}
		}
	}
	dir, err = openStoreDir(agyLayout, true)
	if err != nil {
		return err
	}
	return lock.WithExclusiveFileLock(filepath.Join(dir, ".lock"), func() error {
		if err := syncStoreDirs(dir, agyLayout.subdirs, false); err != nil {
			return err
		}
		var cur agyCurrentBinding
		curErr := readAgyCurrentBinding(dir, r.Root, r.RootID, r.Me, &cur)
		if curErr != nil && !errors.Is(curErr, errAgyNone) {
			// Preserve uncertain/unreadable current state rather than overwriting it.
			return fmt.Errorf("current agy conversation marker unreadable: %w", curErr)
		}
		curID := ""
		if curErr == nil {
			curID = cur.ConversationID
		}
		existing, existingSupersedes, existErr := readAgyConversationRecord(dir, r.ConversationID)
		if existErr != nil && !errors.Is(existErr, errAgyNone) {
			return fmt.Errorf("existing agy conversation record unreadable: %w", existErr)
		}
		hasExisting := existErr == nil
		if hasExisting && (existing.Me != r.Me || !sameAgySeatRoot(existing.Root, existing.RootID, r.Root, r.RootID)) {
			// A conversation already recorded for another seat must not be reassigned.
			return nil
		}

		events, err := readAgyBindingEvents(dir)
		if err != nil {
			return fmt.Errorf("agy conversation transition log unreadable: %w", err)
		}
		eventFile, superseded, openID := agyBindingEventState(events, r)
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
			if err := writeStrictJSON(dir, agyLayout.name, filepath.Join("conversations", r.ConversationID+".json"), agyStoredBindingRecord{AgyBindingRecord: r, Supersedes: supersedes}, "record agy conversation binding"); err != nil {
				return err
			}
		}
		if !hasEvent {
			at := time.Now().UTC()
			if len(events) > 0 && !at.After(events[len(events)-1].at) {
				at = events[len(events)-1].at.Add(time.Nanosecond)
			}
			eventFile, err = writeAgyBindingEvent(dir, r, at)
			if err != nil {
				return err
			}
		}
		if curErr == nil && cur.ConversationID == r.ConversationID && cur.EventFile == eventFile {
			return nil
		}
		return writeStrictJSON(dir, agyLayout.name, filepath.Join("current", currentMarkerKey(r.Root, r.RootID, r.Me)+".json"), agyCurrentBinding{Schema: storeSchema, ConversationID: r.ConversationID, EventFile: eventFile}, "record current agy conversation")
	})
}

// AgyBindings returns every valid recorded agy conversation binding with its
// authoritative transition state. It never creates the store; a missing store
// returns nil. An unreadable current marker or unfinished publication lacking
// its transition event leaves the binding uncertain rather than inferring
// revocation from file timestamps.
func AgyBindings() ([]AgyBinding, error) {
	dir, err := openStoreDir(agyLayout, false)
	if err != nil || dir == "" {
		return nil, err
	}
	events, err := readAgyBindingEvents(dir)
	if err != nil {
		return nil, err
	}

	var out []AgyBinding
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
		k := agySeatKey(e.Root, e.RootID, e.Me)
		if i, ok := open[k]; ok && out[i].ConversationID == e.ConversationID {
			continue
		}
		closeOpen(k, e.at)
		if other, ok := owner[e.ConversationID]; ok {
			closeOpen(other, e.at)
		}
		rec, _, recErr := readAgyConversationRecord(dir, e.ConversationID)
		b := AgyBinding{
			AgyBindingRecord: AgyBindingRecord{
				Schema:         storeSchema,
				ConversationID: e.ConversationID,
				Root:           e.Root,
				Me:             e.Me,
				RootID:         e.RootID,
			},
			Bound: e.at,
		}
		if recErr == nil && rec.Me == e.Me && sameAgySeatRoot(rec.Root, rec.RootID, e.Root, e.RootID) {
			b.AgyBindingRecord = rec
			b.SessionFile = verifiedAgySessionFile(rec)
		}
		open[k] = len(out)
		owner[e.ConversationID] = k
		out = append(out, b)
	}
	for _, i := range open {
		out[i].Uncertain = !confirmedAgyBinding(dir, out[i].ConversationID, out[i].Root, out[i].RootID, out[i].Me)
	}

	convEntries, err := os.ReadDir(filepath.Join(dir, "conversations"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	seen := map[string]bool{}
	for _, b := range out {
		seen[b.ConversationID] = true
	}
	// Include any conversation record lacking a transition event as uncertain
	// (unfinished publication) without guessing revocation.
	for _, entry := range convEntries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !ValidAgyConversationID(id) || seen[id] {
			continue
		}
		rec, _, err := readAgyConversationRecord(dir, id)
		if err != nil {
			continue
		}
		rec.SessionFile = verifiedAgySessionFile(rec)
		out = append(out, AgyBinding{
			AgyBindingRecord: rec,
			Uncertain:        true,
		})
	}
	return out, nil
}

func (r AgyBindingRecord) check() error {
	wantTranscript := AgyTranscriptPath(r.AppDataDir, r.ConversationID)
	switch {
	case r.Schema != storeSchema:
		return fmt.Errorf("unknown schema %d", r.Schema)
	case !ValidAgyConversationID(r.ConversationID):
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

// verifiedAgySessionFile re-validates that rec's session file is the canonical
// transcript path for (rec.AppDataDir, rec.ConversationID) with no symlinks.
func verifiedAgySessionFile(rec AgyBindingRecord) string {
	want := AgyTranscriptPath(rec.AppDataDir, rec.ConversationID)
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

func agySeatKey(root, rootID, me string) string {
	return fsq.PersistedTreeKey(filepath.Clean(root), rootID) + "\x00" + me
}

func sameAgySeatRoot(rootA, rootIDA, rootB, rootIDB string) bool {
	return filepath.Clean(rootA) == filepath.Clean(rootB) && fsq.SamePersistedTreeIdentity(rootIDA, rootIDB)
}

func readAgyBindingEventFile(dir, name string) (parsedAgyBindingEvent, error) {
	if name == "" || filepath.Base(name) != name || !strings.HasSuffix(name, ".json") {
		return parsedAgyBindingEvent{}, fmt.Errorf("invalid agy binding transition filename %q", name)
	}
	var e agyBindingEvent
	path := filepath.Join(dir, "bindings", name)
	if _, err := readStrictJSON(path, agyLayout.maxBytes, errAgyNone, &e); err != nil {
		return parsedAgyBindingEvent{}, err
	}
	if e.Schema != storeSchema || !ValidAgyConversationID(e.ConversationID) ||
		!filepath.IsAbs(e.Root) || filepath.Clean(e.Root) != e.Root ||
		fsq.ValidateHandle(e.Me) != nil || strings.TrimSpace(e.RootID) == "" || e.Bound == "" {
		return parsedAgyBindingEvent{}, fmt.Errorf("invalid agy binding transition %s", name)
	}
	at, err := time.Parse(time.RFC3339Nano, e.Bound)
	if err != nil {
		return parsedAgyBindingEvent{}, fmt.Errorf("invalid agy binding transition timestamp %s: %w", name, err)
	}
	return parsedAgyBindingEvent{agyBindingEvent: e, at: at, name: name}, nil
}

func readAgyBindingEvents(dir string) ([]parsedAgyBindingEvent, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "bindings"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var events []parsedAgyBindingEvent
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		e, err := readAgyBindingEventFile(dir, entry.Name())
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

// agyBindingEventState replays transition events to distinguish:
//   - active authoritative transition for r's seat (eventFile != "", superseded=false)
//   - a conversation superseded by another or bound to a different seat (superseded=true)
//   - an uncommitted/unfinished publication (eventFile == "", superseded=false),
//     returning openID as the conversation currently open for r's seat (or "").
func agyBindingEventState(events []parsedAgyBindingEvent, r AgyBindingRecord) (eventFile string, superseded bool, openID string) {
	target := agySeatKey(r.Root, r.RootID, r.Me)
	open := map[string]string{}
	openFile := map[string]string{}
	owner := map[string]string{}
	seenConv := false
	for _, e := range events {
		k := agySeatKey(e.Root, e.RootID, e.Me)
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

func confirmedAgyBinding(dir, convID, root, rootID, me string) bool {
	rec, _, err := readAgyConversationRecord(dir, convID)
	if err != nil || !sameAgySeatRoot(rec.Root, rec.RootID, root, rootID) || rec.Me != me {
		return false
	}
	var cur agyCurrentBinding
	return readAgyCurrentBinding(dir, rec.Root, rec.RootID, rec.Me, &cur) == nil && cur.ConversationID == convID
}

func writeAgyBindingEvent(dir string, r AgyBindingRecord, at time.Time) (string, error) {
	e := agyBindingEvent{
		Schema:         storeSchema,
		ConversationID: r.ConversationID,
		Root:           filepath.Clean(r.Root),
		Me:             r.Me,
		RootID:         r.RootID,
		Bound:          at.Format(time.RFC3339Nano),
	}
	name := fmt.Sprintf("%020d-%s.json", at.UnixNano(), r.ConversationID)
	if err := writeStrictJSON(dir, agyLayout.name, filepath.Join("bindings", name), e, "record agy conversation binding event"); err != nil {
		return "", err
	}
	return name, nil
}

func readAgyConversationRecord(dir, convID string) (AgyBindingRecord, string, error) {
	var stored agyStoredBindingRecord
	if !ValidAgyConversationID(convID) {
		return AgyBindingRecord{}, "", errAgyNone
	}
	path := filepath.Join(dir, "conversations", convID+".json")
	if _, err := readStrictJSON(path, agyLayout.maxBytes, errAgyNone, &stored); err != nil {
		return AgyBindingRecord{}, "", err
	}
	if err := stored.check(); err != nil {
		return AgyBindingRecord{}, "", fmt.Errorf("invalid agy conversation record %s: %w", convID, err)
	}
	if stored.ConversationID != convID {
		return AgyBindingRecord{}, "", fmt.Errorf("agy conversation record %s names %s", convID, stored.ConversationID)
	}
	if stored.Supersedes != "" && !ValidAgyConversationID(stored.Supersedes) {
		return AgyBindingRecord{}, "", fmt.Errorf("agy conversation record %s has invalid supersedes %q", convID, stored.Supersedes)
	}
	return stored.AgyBindingRecord, stored.Supersedes, nil
}

func readAgyCurrentBinding(dir, root, rootID, handle string, out *agyCurrentBinding) error {
	path := filepath.Join(dir, "current", currentMarkerKey(root, rootID, handle)+".json")
	if _, err := readStrictJSON(path, agyLayout.maxBytes, errAgyNone, out); err != nil {
		return err
	}
	if out.Schema != storeSchema || !ValidAgyConversationID(out.ConversationID) ||
		(out.EventFile != "" && (filepath.Base(out.EventFile) != out.EventFile || !strings.HasSuffix(out.EventFile, ".json"))) {
		return errors.New("invalid current agy binding marker")
	}
	return nil
}

// CurrentBinding reads only the marker and record for one exact root, handle,
// and conversation. A different current conversation is a non-match; malformed
// selected evidence remains an error rather than a capture miss.
func CurrentBinding(root, rootID, me, conversationID string) (AgyBindingRecord, bool, error) {
	root = resolvedPath(root)
	dir, err := openStoreDir(agyLayout, false)
	if errors.Is(err, os.ErrNotExist) {
		return AgyBindingRecord{}, false, nil
	}
	if err != nil {
		return AgyBindingRecord{}, false, err
	}
	var current agyCurrentBinding
	if err := readAgyCurrentBinding(dir, root, rootID, me, &current); errors.Is(err, os.ErrNotExist) || errors.Is(err, errAgyNone) {
		return AgyBindingRecord{}, false, nil
	} else if err != nil {
		return AgyBindingRecord{}, false, err
	}
	if current.ConversationID != conversationID {
		return AgyBindingRecord{}, false, nil
	}
	record, _, err := readAgyConversationRecord(dir, conversationID)
	if errors.Is(err, errAgyNone) {
		return AgyBindingRecord{}, false, nil
	}
	if err != nil {
		return AgyBindingRecord{}, false, err
	}
	if resolvedPath(record.Root) != root || record.Me != me {
		return AgyBindingRecord{}, false, nil
	}
	return record, true, nil
}
