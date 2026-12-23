// Package pi (bridge seam): deliver.go implements the adapter side of the
// pi-bridge protocol v1 paths:
//
//	bridgePath: <AM_ROOT>/agents/<handle>/extensions/pi-bridge/ (see wireNames)
//	requests/<ref>.json   publishRequest — hard-linked into place, create-new (protocol: requests)
//	receipts/<ref>.json   readReceipt — admission proof (protocol: receipts)
//	events/<ref>.jsonl    readEvents — terminal evidence, rotation-tolerant (protocol: events)
//	cancels/<ref>.json    publishCancel — exact cancel, create-new (protocol: bridge revision 5)
//	bridge.liveness       liveness — heartbeat freshness (protocol: liveness)
//
// The adapter writes ONLY requests/ and cancels/ (protocol: ownership); every
// other path is read-only. The file names are the ref itself, which is
// already filename-safe (refSanitize; protocol: identity and layout).
package pi

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// SentinelUnpinned is the epoch sentinel: the epoch an attachment
// publishes before it observes its first receipt while no live generation
// is known. Non-empty and protocol-valid, so stale-epoch protection cannot
// be defeated by ""=="". It addresses no session generation, so a submit
// under it is refused stale_epoch. Only receipts pin a real generation.
const SentinelUnpinned = "unpinned"

// validGeneration reserves the no-address sentinel and the legacy spelling
// of a first-contact epoch. Neither can identify a bridge runtime.
func validGeneration(gen string) bool {
	return protocol.ValidEpoch(gen) && gen != SentinelUnpinned && !strings.HasPrefix(gen, SentinelUnpinned+".")
}

// MinBridgeRevision is the lowest extension bridge_revision that implements
// the request-ownership, refusal, and recovery rules this adapter relies
// on. A live bridge without the marker, or below it, gets no new
// submissions (protocol: bridge revision).
const MinBridgeRevision = 3

// CancelBridgeRevision is the lowest bridge_revision that reads cancels/
// and cancels the request it names (protocol: bridge revision 5). Below it
// the adapter advertises no cancel_request.
const CancelBridgeRevision = 5

// GateBridgeRevision is the lowest bridge_revision that gates a granted run:
// it reads the request field granted and asks the person at the terminal
// before the run's tool calls (protocol: bridge revision 6). A granted
// request carries it as its bridge_revision.
const GateBridgeRevision = 6

// ErrAlreadyDelivered marks the duplicate guard: requests/<ref>.json
// already exists, so the ref was already delivered and must never be
// rewritten or re-sent.
var ErrAlreadyDelivered = errors.New("pi: request already delivered")

// ErrForeignEventStream marks the protocol-string refusal of an event stream carrying a
// foreign protocol string. It is typed so tests and callers can recognise
// the refusal via errors.Is. Lifting rules live in applyObservationLocked and
// are protocol-uniform: the refusal survives an
// absent-or-unreadable log (rotation, truncation) and lifts only when a
// present stream validates as v1 end to end.
var ErrForeignEventStream = errors.New("pi: foreign-protocol event stream")

// deliverRequest is the request JSON contract.
type deliverRequest struct {
	Ref       string `json:"ref"`
	Text      string `json:"text"`
	DeliverAs string `json:"deliver_as"`
	NotAfter  string `json:"not_after"`
	EpochHint string `json:"epoch_hint,omitempty"` // the addressed session generation; the adapter never sends it empty (protocol: session generation and epoch)
	CreatedAt string `json:"created_at"`
	// BridgeRevision is the bridge revision this adapter requires. The
	// extension refuses a request without it, so an adapter that predates
	// the fence cannot send work (protocol: bridge revision).
	BridgeRevision int `json:"bridge_revision"`
	// Origin names where the task came from, so the harness can show it
	// (protocol: requests). Absent unless the carrier named its
	// source, so local, mailbox and Buzz requests carry none.
	Origin *deliverOrigin `json:"origin,omitempty"`
	// Event is nostr:<eventID>, the owner's Buzz event that caused the
	// request, so a layer can fetch and verify it on the relay (protocol:
	// requests). It is a pointer, not proof, and never part of Text. Absent
	// unless the Buzz carrier named the event.
	Event string `json:"event,omitempty"`
	// Granted marks a task that a link's session grant admitted with no
	// signature of its own (protocol: bridge revision 6). Absent on every
	// other request, so their bytes do not change.
	Granted bool `json:"granted,omitempty"`
}

// deliverOrigin is the request's origin: the record's carrier and the
// carrier's own name for its source. Both are always set.
type deliverOrigin struct {
	Carrier string `json:"carrier"`
	Name    string `json:"name"`
}

// maxOriginName bounds origin.name in bytes, which also bounds it in
// characters and UTF-16 units: an extension refuses a longer name and drops
// the whole request with it.
const maxOriginName = 64

// originOf is the request origin from a record's origin map, nil unless the
// carrier and a name of at most maxOriginName bytes are both set (the
// mailbox carrier stamps carrier "amq" and no name).
func originOf(o map[string]string) *deliverOrigin {
	carrier, name := o["carrier"], o["name"]
	if carrier == "" || name == "" || len(name) > maxOriginName {
		return nil
	}
	return &deliverOrigin{Carrier: carrier, Name: name}
}

// eventOf is the event label from an origin: the Buzz event id the carrier
// stamped, labelled as on a Buzz DM's AMQ prompt. For a request it is the
// DM; for an answer, the gesture that answered.
func eventOf(o map[string]string) string {
	if o["carrier"] != "buzz" || o["event"] == "" || o["channel"] == "" {
		return ""
	}
	return "nostr:" + o["event"]
}

// receipt is the receipt JSON contract.
type receipt struct {
	Protocol          string `json:"protocol"`
	Ref               string `json:"ref"`
	SessionGeneration string `json:"session_generation"`
	DeliveredAt       string `json:"delivered_at"`
	PID               int    `json:"pid"`
}

// event is one JSON line of the event stream.
type event struct {
	Protocol          string `json:"protocol"`
	Ref               string `json:"ref"`
	Event             string `json:"event"`
	Text              string `json:"text,omitempty"`
	Error             string `json:"error,omitempty"`
	Reason            string `json:"reason,omitempty"`
	At                string `json:"at,omitempty"`
	Kind              string `json:"kind,omitempty"`
	SessionGeneration string `json:"session_generation,omitempty"`
}

// cancelRecord is the cancels/<ref>.json contract (protocol: bridge
// revision 5).
type cancelRecord struct {
	Protocol string `json:"protocol"`
	Ref      string `json:"ref"`
	At       string `json:"at"`
}

// publishCancel writes the cancel of one ref create-new (the writeAtomicNew
// rules). An existing file returns ErrAlreadyDelivered: the cancel was
// already published and is never rewritten.
func (b bridgeDir) publishCancel(ref string, now time.Time) error {
	payload, err := json.Marshal(cancelRecord{Protocol: b.names.protocol, Ref: ref, At: protocol.FormatTime(now)})
	if err != nil {
		return fmt.Errorf("pi: marshal cancel %s: %v", ref, err)
	}
	return writeAtomicNew(filepath.Join(b.dir, "cancels", refSanitize(ref)+".json"), payload)
}

// maxEventText bounds one event line's text and error to the contract's
// 256 KiB cap, cut on a UTF-8 boundary (protocol: events; mirrors the
// doorbell trace cap). The adapter never trusts a longer line than the
// contract allows.
const maxEventText = 256 * 1024

// MaxSessionFileBytes bounds the length of session_file read from
// bridge.liveness before it is stored or printed; longer paths are dropped.
const MaxSessionFileBytes = 4096

// livenessRecord is the bridge.liveness JSON shape (the doorbell shape plus
// the bridge protocol tag; protocol: protocol string).
type livenessRecord struct {
	Protocol     string `json:"protocol"`
	Live         bool   `json:"live"`
	At           string `json:"at"`
	PID          int    `json:"pid"`
	ProcessStart string `json:"process_start,omitempty"`
	Surface      string `json:"surface"`
	HasUI        bool   `json:"has_ui"`
	// OpenPrompts counts the extension prompts that wait for an answer.
	OpenPrompts int `json:"open_prompts,omitempty"`
	// SessionGeneration is advisory: /new, reload, and fork keep the pid but
	// change the generation, so it may drop a pin that no longer matches,
	// never set one (protocol: session generation and epoch).
	SessionGeneration string `json:"session_generation,omitempty"`
	// BridgeRevision is the extension's implementation revision. 0 means
	// the record carries none (protocol: bridge revision).
	BridgeRevision int `json:"bridge_revision,omitempty"`
	// SessionID is pi's own session id (revision 4): stable across reload
	// and compaction, new on a new session or fork. A relay share pins it.
	SessionID string `json:"session_id,omitempty"`
	// SessionFile is the absolute path of pi's current session file
	// (revision 8); absent when unavailable (for example an in-memory session).
	SessionFile string `json:"session_file,omitempty"`
	// Upgrade is the extension's own remedy for an owner whose bridge is too
	// old, for example the command that updates the pi build that ships it.
	Upgrade string `json:"upgrade,omitempty"`
	// Activity is the activity record version the extension writes; 0 means
	// the record carries none (protocol: activity).
	Activity int `json:"activity,omitempty"`
	// Gate is true when the extension asks the person at the terminal before
	// a granted run's tool calls (protocol: bridge revision 6).
	Gate bool `json:"gate,omitempty"`
	// Doorbell is true when the extension serves the wake doorbell exchange
	// (protocol: bridge revision 7).
	Doorbell bool `json:"doorbell,omitempty"`
	// PromptStateDir and PromptTarget locate the endpoint that serves this
	// exact native session (bridge revision 13). SessionGeneration is its
	// attachment instance.
	PromptStateDir string `json:"prompt_state_dir,omitempty"`
	PromptTarget   string `json:"prompt_target,omitempty"`
}

// heartbeat / freshness: the extension refreshes the heartbeat every 2s and
// a record older than 5s is stale — the doorbell thresholds, one shared
// truth (protocol: liveness).
const (
	heartbeatMaxAge = 5 * time.Second
)

// bridgePath resolves the bridge's extension directory for one handle.
func bridgePath(root, handle string, w wireNames) string {
	return filepath.Join(root, "agents", handle, "extensions", w.dir)
}

// refSanitize makes a request ref safe as a filename. protocol.EncodeRef
// output is the prefix "amqr1_" plus base32 lowercase — already filename-
// safe — so this is the identity; it exists as the single named seam
// if the ref grammar ever grows unsafe characters (protocol: identity and layout).
func refSanitize(ref string) string {
	return ref
}

// bridgeDir is the read/write seam over one extension directory. Production
// New wires the real filesystem; tests may inject stubs per method.
type bridgeDir struct {
	dir  string
	root string
	// names are the wire names of this bridge generation; every receipt,
	// event line, and liveness record must carry names.protocol (protocol: protocol string).
	names wireNames

	// Injectable for tests. Zero funcs fall through to the real files.
	publish func(deliverRequest) error
	receipt func(ref string) (*receipt, error)
	live    func(now time.Time) livenessState
}

// livenessState is the classified heartbeat: live with the age, or dead with
// a typed reason ("absent" | "stale" | "malformed" | "unreadable").
type livenessState struct {
	reportedAt     string
	live           bool
	age            time.Duration
	reason         string
	pid            int    // the live bridge process (set only when live)
	gen            string // the live bridge's advisory generation ("" = not published)
	revision       int    // the live bridge's bridge_revision (0 = not published)
	sessionID      string // the live bridge's pi session id ("" = not published)
	sessionFile    string // the live bridge's pi session file path ("" = not published)
	upgrade        string // the live bridge's own remedy, bounded ("" = not published)
	activity       int    // the live bridge's activity version (0 = not published)
	surface        string // the live bridge's pi run mode ("" = not published)
	hasUI          bool
	openPrompts    int    // extension prompts open in the live bridge
	gate           bool   // the live bridge gates a granted run's tool calls
	doorbell       bool   // the live bridge serves the wake doorbell exchange
	promptStateDir string // the serving endpoint's state directory
	promptTarget   string // this attachment's endpoint target id
}

// publishRequest publishes one request with create-new semantics: an
// existing request file is refused first, and writeAtomicNew hard-links the
// complete, fsynced payload into place. The link is the publication
// boundary — nothing polls a partial file.
func (b bridgeDir) publishRequest(req deliverRequest) error {
	if b.publish != nil {
		return b.publish(req)
	}
	dir := filepath.Join(b.dir, "requests")
	path := filepath.Join(dir, refSanitize(req.Ref)+".json")
	if _, err := os.Stat(path); err == nil {
		// O_EXCL semantics — an existing request file is a positive
		// pre-send duplicate refusal. Never overwrite.
		return fmt.Errorf("%w: %s", ErrAlreadyDelivered, req.Ref)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("pi: stat request %s: %v", req.Ref, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("pi: prepare requests dir: %v", err)
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("pi: marshal request %s: %v", req.Ref, err)
	}
	return writeAtomicNew(path, payload)
}

// writeAtomicNew publishes a COMPLETE payload at path atomically with
// create-new semantics: the fully written and fsynced temp file is
// hard-linked onto the target. link(2) fails with EEXIST when the target
// exists, so the publication is atomic O_EXCL — nothing ever observes a
// partial or empty target file (rename-onto-existing would silently
// overwrite; claim-then-fill would expose an empty file), and a concurrent
// publisher of the same ref loses cleanly (protocol: requests).
func writeAtomicNew(path string, payload []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("pi: prepare dir: %v", err)
	}
	created, err := fsq.CreateNewFile(path, payload, 0o600)
	switch {
	case created:
		return nil // the link published it; a failed directory sync cannot take it back
	case err != nil:
		return fmt.Errorf("pi: publish %s: %v", path, err)
	default:
		return fmt.Errorf("%w: %s", ErrAlreadyDelivered, strings.TrimSuffix(filepath.Base(path), ".json"))
	}
}

// readReceipt reads receipts/<ref>.json (protocol: receipts). Returns (nil, nil) when the
// receipt is absent. A receipt carrying a foreign protocol string (protocol: protocol string) is
// refused, never guessed into evidence.
func (b bridgeDir) readReceipt(ref string) (*receipt, error) {
	if b.receipt != nil {
		return b.receipt(ref)
	}
	data, err := os.ReadFile(filepath.Join(b.dir, "receipts", refSanitize(ref)+".json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pi: read receipt %s: %v", ref, err)
	}
	var rc receipt
	if err := json.Unmarshal(data, &rc); err != nil {
		return nil, fmt.Errorf("pi: parse receipt %s: %v", ref, err)
	}
	if rc.Protocol != "" && rc.Protocol != b.names.protocol {
		return nil, fmt.Errorf("pi: receipt %s: unknown protocol %q (want %q)", ref, rc.Protocol, b.names.protocol)
	}
	if rc.SessionGeneration != "" && !validGeneration(rc.SessionGeneration) {
		return nil, fmt.Errorf("pi: receipt %s names an invalid session generation", ref)
	}
	return &rc, nil
}

// readEvents reads events/<ref>.jsonl (protocol: events), oldest first. Rotation
// tolerance: only the LAST rotation segment is read (the current file); a
// missing file yields no events, never an error.
func (b bridgeDir) readEvents(ref string) ([]event, error) {
	data, err := os.ReadFile(filepath.Join(b.dir, "events", refSanitize(ref)+".jsonl"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pi: read events %s: %v", ref, err)
	}
	var out []event
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			// A partial trailing line (a crash mid-append) is skipped: the
			// terminal line is fsynced by the writer (protocol: events), so an unparsed
			// line is never the terminal evidence.
			continue
		}
		ev.Text, _ = protocol.TruncateText(ev.Text, maxEventText)
		ev.Error, _ = protocol.TruncateText(ev.Error, maxEventText)
		if ev.Protocol != "" && ev.Protocol != b.names.protocol {
			// Refuse an unknown protocol string rather than guessing.
			// A v1 receipt + v2-only event stream must NOT read as "no
			// events" (recovery row 3 would map that to confirmed-running,
			// hiding a terminal state); the whole stream is refused so the
			// run keeps its current state and surfaces the error.
			return nil, fmt.Errorf("%w: %s: unknown protocol %q (want %q)", ErrForeignEventStream, ref, ev.Protocol, b.names.protocol)
		}
		out = append(out, ev)
	}
	return out, nil
}

// liveness reads and classifies bridge.liveness (protocol: liveness): heartbeat freshness
// over the file's mtime (the doorbell pattern), 5s fresh window. The file's
// session_generation advisory never pins (protocol: session generation and epoch); it only drops a stale pin.
func (b bridgeDir) liveness(now time.Time) livenessState {
	if b.live != nil {
		return b.live(now)
	}
	path := filepath.Join(b.dir, "bridge.liveness")
	st, err := os.Stat(path)
	if err != nil {
		return livenessState{reason: "absent"}
	}
	age := now.Sub(st.ModTime())
	if age < 0 {
		age = 0
	}
	if age > heartbeatMaxAge {
		return livenessState{age: age, reason: "stale"}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return livenessState{age: age, reason: "unreadable"}
	}
	var rec livenessRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return livenessState{age: age, reason: "malformed"}
	}
	if rec.Protocol != b.names.protocol {
		// A record without this protocol is not OUR bridge. Treating it as
		// live would let the adapter write requests into a seam owned by a
		// different protocol — refuse the pre-gate.
		return livenessState{age: age, reason: fmt.Sprintf("foreign protocol %q", rec.Protocol)}
	}
	if !rec.Live || rec.PID <= 0 {
		return livenessState{age: age, reason: "malformed"}
	}
	sessionFile := rec.SessionFile
	if len(sessionFile) > MaxSessionFileBytes {
		sessionFile = ""
	}
	return livenessState{live: true, reportedAt: rec.At, age: age, pid: rec.PID, gen: rec.SessionGeneration, revision: rec.BridgeRevision, sessionID: rec.SessionID, sessionFile: sessionFile, upgrade: rec.Upgrade, activity: rec.Activity, surface: rec.Surface, hasUI: rec.HasUI, openPrompts: rec.OpenPrompts, gate: rec.Gate, doorbell: rec.Doorbell, promptStateDir: rec.PromptStateDir, promptTarget: rec.PromptTarget}
}

// sessionAsks is whether the live bridge asks the person at the terminal
// before a granted run's tool calls, and why, from one liveness read. pi has
// no approval mode of its own, so only the bridge's gate asks: a fresh live
// record of revision GateBridgeRevision or later that publishes gate true
// for the tui surface.
func sessionAsks(live livenessState) (bool, string) {
	switch {
	case !live.live:
		return false, "mode_unreadable"
	case live.revision < GateBridgeRevision || !live.gate:
		return false, "the pi bridge does not gate tool calls"
	case live.surface != "tui":
		return false, fmt.Sprintf("the pi session runs in %s mode, with no terminal to ask at", live.surface)
	}
	return true, "the pi bridge gates tool calls"
}

// listReceipts returns every parseable receipt, ordered oldest-first by
// file mtime then name (deterministic; recovery only needs a
// deterministic sweep and the pinned epoch ends at the last receipt
// applied). Unparseable/junk files are skipped, never guessed into
// evidence.
func (b bridgeDir) listReceipts() []receipt {
	entries, err := os.ReadDir(filepath.Join(b.dir, "receipts"))
	if err != nil {
		return nil
	}
	type named struct {
		name  string
		mtime time.Time
	}
	files := make([]named, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, named{name: strings.TrimSuffix(e.Name(), ".json"), mtime: info.ModTime()})
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].mtime.Equal(files[j].mtime) {
			return files[i].mtime.Before(files[j].mtime)
		}
		return files[i].name < files[j].name
	})
	out := make([]receipt, 0, len(files))
	for _, f := range files {
		rc, err := b.readReceipt(f.name)
		if err != nil || rc == nil {
			continue
		}
		// The protocol ref is exactly the filename: protocol.EncodeRef
		// output (prefix "amqr1_" + base32 lowercase) is already a safe
		// filename, and refSanitize is the identity over it.
		rc.Ref = f.name
		out = append(out, *rc)
	}
	return out
}

// listEventRefs returns the ref of every event stream file, sorted by name.
// Recovery uses it to find refused refs that have no receipt.
func (b bridgeDir) listEventRefs() []string {
	entries, err := os.ReadDir(filepath.Join(b.dir, "events"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		out = append(out, strings.TrimSuffix(e.Name(), ".jsonl"))
	}
	sort.Strings(out)
	return out
}

// ProtocolV1 is the protocol string of kind "pi". Every receipt/event
// line carries it; the adapter refuses an unknown string rather than
// guessing.
const ProtocolV1 = "amq:pi-bridge:v1"

// ProtocolACPHost is the protocol string of kind "acp": the extension side
// is an amq-acp host serving an ACP agent.
const ProtocolACPHost = "amq:acp-host:v1"

// wireNames is the set of names one bridge generation puts on disk and on
// the wire: the extension directory, the protocol string, the run-id prefix
// the endpoint persists as the native run, and the harness name the owner
// sees.
type wireNames struct {
	dir       string
	protocol  string
	runPrefix string
	harness   string
}

// piWire is the wire of kind "pi".
var piWire = wireNames{dir: "pi-bridge", protocol: ProtocolV1, runPrefix: "pi:", harness: "pi"}

// acpWire is the wire of kind "acp".
var acpWire = wireNames{dir: "acp-host", protocol: ProtocolACPHost, runPrefix: "acp:", harness: "acp"}
