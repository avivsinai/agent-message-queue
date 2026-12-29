// Package dialog carries harness permission dialogs to Buzz and answers back.
// A harness seam (a hook, an app-server client, a bridge) opens a request
// for a live binding; the Buzz agent posts it and writes the owner's answer;
// the seam applies the answer, unless the terminal answered first. The
// first create of resolved/<id>.json decides how a dialog ended.
//
//	<binding store dir>/dialogs/<binding name>/
//	  requests/<id>.json  the seam: one open dialog
//	  answers/<id>.json   the Buzz agent: the owner's answer
//	  decisions/<id>.json the seam: private proof for the approval store
//	  resolved/<id>.json  whoever closed the dialog first
//	  events/<event>      the Buzz agent: the one dialog an owner message answers
//	  owner.json          the Buzz agent: whose messages command the session
//	  commands/<event>    the seat's wake: an owner command it took, once
//
// Directories are 0700 and files 0600. A request is written whole by
// rename; an answer, a resolution and an event binding are written whole and
// create-exclusive, so the first writer wins and a reader never sees a
// partial file. An event binding is never removed.
package dialog

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
)

// Option is one choice the dialog offers.
type Option struct {
	N     int    `json:"n"`              // 1-based, as shown in Buzz
	Label string `json:"label"`          // "Allow once", "Allow this session", "Deny", or the harness's own label
	Value string `json:"value"`          // harness-specific decision token the seam applies
	Deny  bool   `json:"deny,omitempty"` // the option ❌ selects
	// Scope says how long the decision holds, for an allow and for a deny:
	// an allow or a deny that holds for this one action is once; one that
	// persists is always. A turn or a session holds for the named span.
	// A Codex cancel and every unclassified option have none.
	Scope string `json:"scope,omitempty"`
}

const (
	ScopeOnce    = "once"
	ScopeTurn    = "turn"
	ScopeSession = "session"
	ScopeAlways  = "always"
)

// ApproveOption returns the offer an approving word or ✅ takes. A typed
// allow picks the narrowest once, turn or session, never an always choice.
// Untyped dialogs retain the first-option rule for questions, pi and records
// that an older seam opened.
var approvalScopes = map[string]int{ScopeOnce: 1, ScopeTurn: 2, ScopeSession: 3}

func ApproveOption(r Request) (Option, bool) {
	typed := false
	best := 0
	for _, o := range r.Options {
		if o.Scope != "" {
			// A typed dialog never falls back to the positional rule, even
			// when its only typed choice is a denial.
			typed = true
		}
		if o.Deny {
			// A deny is never the approving choice, at any scope.
			continue
		}
		scope := approvalScopes[o.Scope]
		if scope != 0 && (best == 0 || scope < best) {
			best = scope
		}
	}
	for _, o := range r.Options {
		if o.Deny {
			continue
		}
		if !typed && o.N == 1 {
			return o, true
		}
		if approvalScopes[o.Scope] == best && best != 0 {
			return o, true
		}
	}
	return Option{}, false
}

// Request is one open dialog.
type Request struct {
	ID            string    `json:"id"`                  // unique, filename-safe (NewID)
	Harness       string    `json:"harness"`             // claude | codex | pi | acp
	Session       string    `json:"session"`             // native session id when known
	Tool          string    `json:"tool"`                // e.g. Bash, Edit, mcp__srv__tool, exec, apply_patch
	Text          string    `json:"text"`                // the dialog body as Buzz shows it
	Options       []Option  `json:"options"`             // empty for a free-text dialog without choices
	FreeText      bool      `json:"free_text,omitempty"` // any reply text is the answer
	QuestionCount int       `json:"question_count,omitempty"`
	Truncated     bool      `json:"truncated,omitempty"` // producer cut the displayed text; full decision is terminal-only
	Kind          string    `json:"kind,omitempty"`      // question or permission; empty in older requests
	OpenedAt      time.Time `json:"opened_at"`
	// ExpiresAt bounds external dialogs whose opening hook has already exited.
	// Zero retains the receiver's existing seam-liveness behavior.
	ExpiresAt time.Time `json:"expires_at,omitempty"`
	PID       int       `json:"pid"` // the waiting seam process
	// Turn is the native turn the dialog belongs to, when the seam has it
	// in hand (Codex). Empty where no harness reports one.
	Turn string `json:"turn,omitempty"`
	// Complete is the seam's positive evidence that Text holds everything
	// the harness shows for this decision and was not cut. Only a complete
	// dialog may be published to a link; every other dialog is answered on
	// the machine. Unset means not proven.
	Complete bool `json:"complete,omitempty"`
	// ApprovalRequest and ToolCallID bind a gated dialog to its exact ledger
	// request and original harness call. Ordinary permission dialogs leave them empty.
	ApprovalRequest string `json:"approval_request,omitempty"`
	ToolCallID      string `json:"tool_call_id,omitempty"`
	// PromptID is an opaque deterministic correlation ID ("p-" + 32 hex chars)
	// shared between parallel hooks for the same prompt event (e.g. Claude
	// PermissionRequest). It carries no command text or secrets.
	PromptID string `json:"prompt_id,omitempty"`
}

// Answer is the owner's answer from Buzz.
type Answer struct {
	ID     string    `json:"id"`
	Option int       `json:"option,omitempty"` // Option.N chosen
	Text   string    `json:"text,omitempty"`   // free-text answer
	By     string    `json:"by"`               // "buzz", "link", ...
	At     time.Time `json:"at"`
	// DocumentDigest and Credential name the signed answer document a
	// link's answer took. On board decisions they hold a request-bound
	// operation digest and a non-secret authenticated-action receipt.
	// They are empty on Buzz or terminal answers.
	DocumentDigest string `json:"document_digest,omitempty"`
	Credential     string `json:"credential,omitempty"`
	// Event is the signed owner message or verified board operation that
	// typed this answer; "" for a reaction. One event answers at most one
	// dialog (BindEvent).
	Event string `json:"event,omitempty"`
	// SignedEvent and ReceivedAt retain external owner proof for independent
	// verification on retry. Agent identifies the enrolled machine credential;
	// Channel and PostEvent bind the signed reply to the published dialog.
	SignedEvent json.RawMessage `json:"signed_event,omitempty"`
	ReceivedAt  time.Time       `json:"received_at,omitempty"`
	Agent       string          `json:"agent,omitempty"`
	Channel     string          `json:"channel,omitempty"`
	PostEvent   string          `json:"post_event,omitempty"`
	// NoticePending and NoticeAttempts are machine-agent delivery metadata,
	// not owner proof. External answers commit with a pending retry notice.
	NoticePending  bool `json:"notice_pending,omitempty"`
	NoticeAttempts int  `json:"notice_attempts,omitempty"`
}

// Resolution outcomes and closers.
const (
	OutcomeAllowed  = "allowed"
	OutcomeDenied   = "denied"
	OutcomeAnswered = "answered"
	OutcomeTerminal = "terminal"
	OutcomeExpired  = "expired"

	ByBuzz     = "buzz"
	ByTerminal = "terminal"
	ByTimeout  = "timeout"
	// ByLink is the closer of a link's answer applied by the answer seam
	// (the passkey-signed answer record). Set on resolutions, not answers:
	// an answer the owner typed still says by.
	ByLink = "link"
	// ByBoard marks an answer made through an authenticated board handler.
	// The gate receiver requires exact private denial proof and rejects board
	// approval; this string alone is not evidence.
	ByBoard = "board"
)

// Resolved records how a dialog ended.
type Resolved struct {
	ID      string    `json:"id"`
	Outcome string    `json:"outcome"`         // OutcomeAllowed, OutcomeDenied, OutcomeAnswered, OutcomeTerminal or OutcomeExpired
	Label   string    `json:"label,omitempty"` // chosen option label, or why an expired dialog expired, for the Buzz edit
	By      string    `json:"by"`              // ByBuzz, ByTerminal or ByTimeout
	At      time.Time `json:"at"`
}

// maxFileBytes bounds every dialog file read.
const maxFileBytes = 256 << 10

var idRe = regexp.MustCompile(`^d-[0-9a-f]{32}$`)

// NewID returns a fresh dialog id: "d-" and 32 hex characters.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return "d-" + hex.EncodeToString(b[:])
}

// The roles a link answer can carry, as the stored interaction names them.
const (
	RoleApprove = "approve"
	RoleDeny    = "deny"
)

// Root is the directory that holds every binding's dialogs directory.
func Root() (string, error) {
	path, err := binding.Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "dialogs"), nil
}

// DirFor returns the dialogs directory of a binding, creating it and its
// requests/, answers/, decisions/, resolved/ and events/ subdirectories.
func DirFor(bindingName string) (string, error) {
	if bindingName != binding.LegacyName {
		if err := binding.ValidName(bindingName); err != nil {
			return "", err
		}
	}
	root, err := Root()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, bindingName)
	for _, sub := range []string{"requests", "answers", "decisions", "resolved", "events"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// DirRead is DirFor without creating anything: the read-side path of a
// binding's dialogs directory. A retired binding's deleted directory is
// never recreated by an outcome lookup — a missing directory simply reads
// as no files (wrap with os.IsNotExist to tell that apart from a real
// error).
func DirRead(bindingName string) (string, error) {
	if bindingName != binding.LegacyName {
		if err := binding.ValidName(bindingName); err != nil {
			return "", err
		}
	}
	root, err := Root()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, bindingName), nil
}

// Owner is whose Buzz messages act on a binding's session: the owner's key,
// the channel its commands come from, and the session identity the binding
// had when the Buzz agent wrote the record. The Buzz agent writes it when
// it takes an owner command; the seat that types the command verifies the
// signed message against it, as a seam trusts an answer this agent wrote.
type Owner struct {
	PubKey  string `json:"pubkey"`
	Channel string `json:"channel"`
	Target  string `json:"target"`
}

const ownerFile = "owner.json"

// WriteOwner replaces the owner record of the dialogs directory dir.
func WriteOwner(dir string, o Owner) error {
	raw, err := json.Marshal(o)
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), ownerFile), raw, 0o600)
	return err
}

// ReadOwner reads the owner record of the binding bindingName. It creates
// nothing; a binding that never took a command has none (os.ErrNotExist).
func ReadOwner(bindingName string) (Owner, error) {
	if bindingName != binding.LegacyName {
		if err := binding.ValidName(bindingName); err != nil {
			return Owner{}, err
		}
	}
	root, err := Root()
	if err != nil {
		return Owner{}, err
	}
	var o Owner
	path := filepath.Join(root, bindingName, ownerFile)
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return Owner{}, os.ErrNotExist
		}
	}
	f, _, err := fsq.OpenRegularNoFollowBounded(path, maxFileBytes)
	if err != nil {
		return Owner{}, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(f)
	if err != nil {
		return Owner{}, err
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		return Owner{}, err
	}
	return o, nil
}

// TakeCommand records, once, that the seat of binding bindingName took the
// owner command of event, and reports whether this call did; false means it
// was taken before. Records older than keep are removed first: keep must
// outlast every event the seat still accepts.
func TakeCommand(bindingName, event string, now time.Time, keep time.Duration) (bool, error) {
	if !eventRe.MatchString(event) {
		return false, fmt.Errorf("invalid event id %q", event)
	}
	dir, err := DirFor(bindingName)
	if err != nil {
		return false, err
	}
	taken := filepath.Join(dir, "commands")
	if err := os.MkdirAll(taken, 0o700); err != nil {
		return false, err
	}
	entries, err := os.ReadDir(taken)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) > keep {
			_ = os.Remove(filepath.Join(taken, e.Name()))
		}
	}
	f, err := os.OpenFile(filepath.Join(taken, event), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := f.Close(); err != nil {
		return true, err
	}
	// The record is dated by the caller's clock, the clock that prunes it.
	return true, os.Chtimes(filepath.Join(taken, event), now, now)
}

// ForgetCommand removes the record that the seat of binding bindingName
// took event. Only a seat that wrote nothing of the command forgets it, so
// the command can be typed later.
func ForgetCommand(bindingName, event string) error {
	if !eventRe.MatchString(event) {
		return fmt.Errorf("invalid event id %q", event)
	}
	root, err := Root()
	if err != nil {
		return err
	}
	return os.Remove(filepath.Join(root, bindingName, "commands", event))
}

// Open writes requests/<id>.json.
func Open(dir string, r Request) error {
	if !idRe.MatchString(r.ID) {
		return fmt.Errorf("dialog id %q is not one NewID mints", r.ID)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), "requests", r.ID+".json"), raw, 0o600)
	return err
}

// OpenRequestIDs lists the dialog ids whose request file exists in the
// binding's dialog directory at this moment, from a plain directory
// listing: no record is read and none is filtered, so the result is a
// complete baseline of what is on disk, an answered-but-unresolved dialog
// included. A missing directory is the empty list; any other read error is
// returned. The caller decides what an unlistable directory means.
func OpenRequestIDs(bindingName string) ([]string, error) {
	root, err := Root()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(root, bindingName, "requests"))
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, e := range entries {
		// Every matching name counts, whatever its directory entry type:
		// Requests and readJSON select by filename only, so the baseline
		// excluded at run start must cover every name they could later
		// select, of any type.
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && idRe.MatchString(id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// Requests returns the open requests, those with no resolved/<id>.json,
// oldest first. An unreadable request file is skipped.
func Requests(dir string) ([]Request, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "requests"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Request
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !idRe.MatchString(id) {
			continue
		}
		if _, done, _ := ReadResolved(dir, id); done {
			continue
		}
		var r Request
		if found, err := readJSON(filepath.Join(dir, "requests", e.Name()), &r); err != nil || !found || r.ID != id {
			continue
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].OpenedAt.Before(out[j].OpenedAt) })
	return out, nil
}

// WriteAnswer writes answers/<id>.json; false when an answer exists already.
func WriteAnswer(dir string, a Answer) (bool, error) {
	var req Request
	found, err := readID(dir, "requests", a.ID, &req)
	if err != nil {
		return false, err
	}
	if found && External(req) {
		a.NoticePending = true
	}
	return createExclusive(filepath.Join(dir, "answers"), a.ID, a)
}

// The refusals WriteLinkAnswer returns. A caller maps them to the link
// reply codes: gone and answered to already_resolved, no such choice to
// invalid, anything else to internal.
var (
	// ErrLinkDialogGone: the answers directory or the request file is
	// missing, or a resolution already exists — there is no open dialog
	// to answer.
	ErrLinkDialogGone = errors.New("the dialog is not open for an answer")
	// ErrLinkNoSuchChoice: the label does not name exactly one once-scope
	// option of the dialog record.
	ErrLinkNoSuchChoice = errors.New("the label names no single link choice")
	// ErrLinkAnswered: an answer file exists already; the first answer
	// wins.
	ErrLinkAnswered = errors.New("an answer exists already")
	// ErrLinkDialogChanged: the record file no longer renders the dialog
	// the signed document covers — the digest computed from the pinned
	// read does not match the signed one, or the record renders nothing.
	ErrLinkDialogChanged = errors.New("the dialog changed since the document was signed")
)

// WriteLinkAnswer records the link's answer for one open dialog: the
// whole write holds opened directory handles — the binding's dialog
// directory opened as a direct, non-symlink child of its parent with its
// identity confirmed the way fsq's held creation does, the answers
// directory opened the same way beneath it — so a rename or replacement
// of any directory on the path after the open can never redirect a step
// to a different tree, and a link at either level refuses with
// ErrLinkDialogGone and creates nothing. The record file is read through
// the handle; the signed interaction digest is computed from those bytes
// with the render publication uses and must match interactionDigest, or
// the write refuses ErrLinkDialogChanged: the signature covers the dialog
// as the record holds it now, not as publication stored it. The option is
// then mapped from the same pinned request: the label names exactly one
// once-scope choice whose deny-ness matches role, else
// ErrLinkNoSuchChoice. The answer file is created exclusively through the
// answers handle — the first answer wins, ErrLinkAnswered otherwise — and
// the syncs run through the pinned fsq sync the fault seam covers; a
// returned sync error leaves the record written but unconfirmed. No step
// re-reads a pathname after the opens.
func WriteLinkAnswer(dir, id, label, role, interactionDigest, documentDigest, credential string) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("dialog id %q is not one NewID mints: %w", id, ErrLinkDialogGone)
	}
	if role != RoleApprove && role != RoleDeny {
		return fmt.Errorf("answer role %q is neither approve nor deny: %w", role, ErrLinkNoSuchChoice)
	}
	// The dialog directory is pinned through its parent: opened as a
	// direct child with no link followed, its identity the same object
	// before and after the open.
	dialogRoot, closeStore, err := openPinnedChild(filepath.Dir(dir), filepath.Base(dir))
	if err != nil {
		return fmt.Errorf("dialog directory %s: %w", dir, ErrLinkDialogGone)
	}
	defer closeStore()
	defer func() { _ = dialogRoot.Close() }()
	answers, err := dialogRoot.OpenDirectChild("answers")
	if err != nil {
		return fmt.Errorf("answers directory missing: %w", ErrLinkDialogGone)
	}
	defer func() { _ = answers.Close() }()

	// One read of the record, through the handle: the digest, the option
	// map and the answer all come from these bytes.
	var res Resolved
	if resolved, err := readIDFile(dialogRoot, "resolved", id, &res); err != nil {
		return fmt.Errorf("dialog %s unreadable: %w", id, ErrLinkDialogGone)
	} else if resolved {
		return fmt.Errorf("dialog %s is resolved: %w", id, ErrLinkDialogGone)
	}
	var taken Answer
	if answered, err := readIDFile(answers, ".", id, &taken); err != nil {
		return fmt.Errorf("dialog %s unreadable: %w", id, ErrLinkDialogGone)
	} else if answered {
		return fmt.Errorf("answer for %s recorded first: %w", id, ErrLinkAnswered)
	}
	var req Request
	requested, err := readIDFile(dialogRoot, "requests", id, &req)
	if err != nil || !requested {
		return fmt.Errorf("dialog %s not open: %w", id, ErrLinkDialogGone)
	}

	// The signature covers the record as it stands now.
	rendered, ok := RenderLinkInteraction(req)
	if !ok {
		return fmt.Errorf("dialog %s no longer renders a link dialog: %w", id, ErrLinkDialogChanged)
	}
	digest, err := InteractionDigest(rendered)
	if err != nil {
		return fmt.Errorf("dialog %s: %w", id, err)
	}
	if digest != interactionDigest {
		return fmt.Errorf("dialog %s no longer matches the signed document: %w", id, ErrLinkDialogChanged)
	}

	// The option is mapped from the same pinned request: exactly one
	// once-scope choice carries the label and the expected role.
	var chosen *Option
	for i := range req.Options {
		o := req.Options[i]
		if o.Scope != ScopeOnce || o.Label != label || o.Deny != (role == RoleDeny) {
			continue
		}
		if chosen != nil {
			return fmt.Errorf("label %q names more than one link choice: %w", label, ErrLinkNoSuchChoice)
		}
		chosen = &req.Options[i]
	}
	if chosen == nil {
		return fmt.Errorf("label %q names no %s link choice of dialog %s: %w", label, role, id, ErrLinkNoSuchChoice)
	}
	a := Answer{
		ID:             id,
		Option:         chosen.N,
		By:             ByLink,
		At:             time.Now().UTC(),
		DocumentDigest: documentDigest,
		Credential:     credential,
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	// Whole-file, exclusive publication through the held answers handle:
	// WriteFileWholeExclusive writes a synced temp file and hard-links it
	// onto the answer's name without replacement, so an interruption can
	// never leave an empty or partial file at the final name, where it
	// would block every later answer. An existing name is the first
	// answer's win. The pinned syncs the fault seam covers carry the file
	// and its directory entries to durability; a returned sync error
	// leaves the record written but unconfirmed.
	if err := answers.WriteFileWholeExclusive(".", id+".json", raw, 0o600); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("answer for %s recorded first: %w", id, ErrLinkAnswered)
		}
		return err
	}
	return dialogRoot.SyncDir(".")
}

// openPinnedChild opens name as a direct, non-symlink directory child of
// base with its identity confirmed across the open: the way fsq's held
// creation opens a child, at the level the dialog store hands out. It
// returns the child root and the parent store's close: OpenDirectChild
// returns an independently owned root, so the caller closes the child
// first and then the parent, deterministically — no GC.
func openPinnedChild(base, name string) (*fsq.DeliveryRoot, func(), error) {
	identity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		return nil, nil, err
	}
	store, err := fsq.OpenDeliveryRoot(base, identity)
	if err != nil {
		return nil, nil, err
	}
	child, err := store.OpenDirectChild(name)
	if err != nil {
		_ = store.Close()
		return nil, nil, err
	}
	return child, func() { _ = store.Close() }, nil
}

// readIDFile reads one id file of a dialog directory through an opened
// root handle: ok=false when it does not exist.
func readIDFile(root *fsq.DeliveryRoot, sub, id string, v any) (bool, error) {
	name := filepath.Join(sub, id+".json")
	raw, err := root.ReadFile(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return false, err
	}
	return true, nil
}

// eventRe matches a signed message id: 64 lowercase hex characters.
var eventRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// BindEvent makes request id the one dialog that the owner message event
// answers, unless event is bound already, and returns the dialog it is bound
// to. The first binding wins and is never removed, so one message answers at
// most one dialog across workers and restarts.
func BindEvent(dir, event, id string) (string, error) {
	if !eventRe.MatchString(event) {
		return "", fmt.Errorf("event id %q is not 64 lowercase hex characters", event)
	}
	if !idRe.MatchString(id) {
		return "", fmt.Errorf("dialog id %q is not one NewID mints", id)
	}
	sub := filepath.Join(dir, "events")
	won, err := linkExclusive(sub, event, []byte(id))
	if err != nil || won {
		return id, err
	}
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(sub, event), int64(len(id)))
	if err != nil {
		return "", err
	}
	if bound := string(raw); idRe.MatchString(bound) {
		return bound, nil
	}
	return "", fmt.Errorf("event %s binds no dialog id", event)
}

// RejectAnswer removes answers/<id>.json, so the dialog is open again and
// the owner's next answer can be written. A seam calls it for an answer that
// fits none of its options; an answer left in place would keep the dialog
// answered, and nothing would read the owner's next reply.
func RejectAnswer(dir, id string) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("dialog id %q is not one NewID mints", id)
	}
	err := os.Remove(filepath.Join(dir, "answers", id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// RecordOwnerDecision writes the private owner evidence used by the gate.
// The mirror does not publish decisions/. The receiver writes resolved/ only
// after the authoritative store accepts or denies this evidence.
func RecordOwnerDecision(dir string, r Resolved) (bool, error) {
	return createExclusive(filepath.Join(dir, "decisions"), r.ID, r)
}

// ReadOwnerDecision reads private owner evidence written by the receiver.
func ReadOwnerDecision(dir, id string) (Resolved, bool, error) {
	var r Resolved
	ok, err := readID(dir, "decisions", id, &r)
	return r, ok, err
}

// Resolve writes resolved/<id>.json; false when the dialog was resolved first
// by someone else. This is the owner-visible outcome, not gate proof.
func Resolve(dir string, r Resolved) (bool, error) {
	return createExclusive(filepath.Join(dir, "resolved"), r.ID, r)
}

// Phase is where one dialog is in its lifecycle.
type Phase string

const (
	// PhaseOpen: the request waits for an answer.
	PhaseOpen Phase = "open"
	// PhaseAnswered: the owner's answer waits for the seam to apply it.
	PhaseAnswered Phase = "answered"
	// PhaseResolved: the dialog ended; how is in its Resolved.
	PhaseResolved Phase = "resolved"
)

// Lookup returns the phase of dialog id with the files that decide it:
// resolved when resolved/<id>.json exists, whatever else does; else answered
// when answers/<id>.json exists; else open when requests/<id>.json exists.
// The request is returned when its file still exists. An error wrapping
// os.ErrNotExist means none of the three files exists. A resolution is
// authoritative: a leftover answer or request that cannot be read never
// hides it, so those are only best-effort details of a resolved dialog.
func Lookup(dir, id string) (Phase, Request, *Answer, *Resolved, error) {
	var (
		req Request
		ans Answer
		res Resolved
	)
	resolved, err := readID(dir, "resolved", id, &res)
	if err != nil {
		return "", Request{}, nil, nil, err
	}
	if resolved {
		var a *Answer
		if ok, err := readID(dir, "answers", id, &ans); err == nil && ok {
			a = &ans
		}
		if ok, err := readID(dir, "requests", id, &req); err != nil || !ok {
			req = Request{}
		}
		return PhaseResolved, req, a, &res, nil
	}
	answered, err := readID(dir, "answers", id, &ans)
	if err != nil {
		return "", Request{}, nil, nil, err
	}
	requested, err := readID(dir, "requests", id, &req)
	if err != nil {
		return "", Request{}, nil, nil, err
	}
	var a *Answer
	if answered {
		a = &ans
	}
	switch {
	case answered:
		return PhaseAnswered, req, a, nil, nil
	case requested:
		return PhaseOpen, req, nil, nil, nil
	}
	return "", Request{}, nil, nil, fmt.Errorf("dialog %s: %w", id, os.ErrNotExist)
}

// ReadResolved reads resolved/<id>.json; ok=false when the dialog is open.
func ReadResolved(dir, id string) (Resolved, bool, error) {
	var r Resolved
	ok, err := readID(dir, "resolved", id, &r)
	return r, ok, err
}

// FindBinding returns the live binding name that serves this seam: a
// mailbox binding with Root==root and Handle==handle, else a binding whose
// NativeSession or Codex app-server thread is session. A mailbox binding
// carries its session's channel, so it is preferred. ("", nil) when none
// does. A binding proven ended serves nothing. Unreadable files stay hidden;
// callers that fail closed on unknown binding evidence use
// FindBindingWithUnreadable.
func FindBinding(root, handle, session string) (string, error) {
	name, _, err := FindBindingWithUnreadable(root, handle, session)
	return name, err
}

// FindBindingWithUnreadable is FindBinding and also returns the binding files
// skipped because they could not be read. A valid match remains usable when an
// unrelated file is damaged; no match plus unreadable evidence is uncertain,
// not proof that nobody can serve the session.
func FindBindingWithUnreadable(root, handle, session string) (string, []string, error) {
	list, unreadable, err := binding.ListWithUnreadable()
	if err != nil {
		if errors.Is(err, binding.ErrNone) || errors.Is(err, os.ErrNotExist) {
			return "", nil, nil
		}
		return "", nil, err
	}
	root = canonical(root)
	var nativeName string
	for _, b := range list {
		mailbox := b.Mailbox() && root != "" && handle != "" && b.Handle == handle && canonical(b.Root) == root
		native := session != "" && (b.NativeSession == session || b.AppServer.Thread == session)
		if !mailbox && !native {
			continue
		}
		if state, _ := b.Liveness(); state == binding.Ended {
			continue
		}
		if mailbox {
			return b.Name, unreadable, nil
		}
		if nativeName == "" {
			nativeName = b.Name
		}
	}
	return nativeName, unreadable, nil
}

// FindMailboxBinding returns one positively live mailbox binding that exactly
// matches the canonical root and handle. Unknown liveness and native bindings
// never qualify. Generic FindBinding keeps its broader discovery behavior.
func FindMailboxBinding(root, handle, _ string) (string, error) {
	list, err := binding.List()
	if err != nil {
		if errors.Is(err, binding.ErrNone) || errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	root = canonical(root)
	found := ""
	for _, bound := range list {
		if root == "" || handle == "" || !bound.Mailbox() || bound.Handle != handle || canonical(bound.Root) != root {
			continue
		}
		if state, _ := bound.Liveness(); state != binding.Live {
			continue
		}
		if found != "" {
			return "", fmt.Errorf("multiple live mailbox bindings for %s", handle)
		}
		found = bound.Name
	}
	return found, nil
}

// OpenRequestsBounded scans at most maxScan entries in dir/requests and reads
// at most maxRead open, unanswered, posted request files that satisfy keep
// without reading resolved, answered, or unposted request bodies. It returns
// truncated=true when the directory exceeds maxScan entries or more than
// maxRead matching open requests exist. A missing requests directory returns
// nil, false, nil.
func OpenRequestsBounded(dir string, posted func(id string) bool, keep func(Request) bool, maxRead, maxScan int) ([]Request, bool, error) {
	if maxRead <= 0 || maxScan <= 0 {
		return nil, false, nil
	}
	reqDir := filepath.Join(dir, "requests")
	f, err := os.Open(reqDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	names, err := f.Readdirnames(maxScan + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	truncated := false
	if len(names) > maxScan {
		truncated = true
		names = names[:maxScan]
	}
	sort.Strings(names)
	var out []Request
	for _, name := range names {
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !idRe.MatchString(id) {
			continue
		}
		// Skip resolved or answered dialogs before reading requests/<id>.json.
		if _, err := os.Lstat(filepath.Join(dir, "resolved", name)); err == nil || !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, "answers", name)); err == nil || !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if posted != nil && !posted(id) {
			continue
		}
		phase, req, _, _, err := Lookup(dir, id)
		if err != nil || phase != PhaseOpen {
			continue
		}
		if keep != nil && !keep(req) {
			continue
		}
		if len(out) >= maxRead {
			truncated = true
			break
		}
		out = append(out, req)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].OpenedAt.Equal(out[j].OpenedAt) {
			return out[i].OpenedAt.Before(out[j].OpenedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, truncated, nil
}

// AnswerHint describes the exact Buzz reply/reaction forms ParseAnswer accepts
// for r (without a trailing period), or "" when r is terminal-only (no options
// and not FreeText). It advertises denial only when a real Deny option exists.
func AnswerHint(r Request) string {
	var how []string
	approve, canApprove := ApproveOption(r)
	deny := false
	for _, o := range r.Options {
		if o.Deny {
			deny = true
			break
		}
	}
	if len(r.Options) > 0 {
		if canApprove {
			how = append(how, fmt.Sprintf("React ✅ = %d", approve.N))
		}
		if deny {
			how = append(how, "❌ = Deny")
		}
		tail := "or reply a number"
		if canApprove {
			tail += " / yes"
		}
		if deny {
			tail += " / no"
		}
		how = append(how, tail)
	}
	if r.FreeText {
		how = append(how, "or reply with your answer")
	}
	return strings.Join(how, ", ")
}

// HasOptionNumberForm reports whether reply has the phone's numeric form:
// ASCII digits with one optional trailing dot. It does not require the value
// to fit in an int, so callers can recognize every numeric-looking label.
func HasOptionNumberForm(reply string) bool {
	text := strings.TrimSpace(reply)
	text = strings.TrimSuffix(text, ".")
	if text == "" {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// OptionNumber parses the phone's numeric pick. Values outside int range
// have numeric form but are not valid picks.
func OptionNumber(reply string) (int, bool) {
	if !HasOptionNumberForm(reply) {
		return 0, false
	}
	text := strings.TrimSuffix(strings.TrimSpace(reply), ".")
	number, err := strconv.Atoi(text)
	return number, err == nil
}

// ParseAnswer maps a Buzz reply to an answer: "N" picks option N;
// "yes"/"y"/"approve"/"✅" picks the narrowest approval scope; "no"/"n"/"reject"/"❌" picks the
// Deny option; any other non-empty text is a free-text answer when
// r.FreeText. ok=false when the reply is not an answer.
func ParseAnswer(r Request, reply string) (Answer, bool) {
	text := strings.TrimSpace(reply)
	word := strings.ToLower(strings.TrimRight(strings.TrimSuffix(text, "️"), ".!"))
	pick := func(n int) (Answer, bool) {
		return Answer{ID: r.ID, Option: n, By: ByBuzz, At: time.Now().UTC()}, true
	}
	if n, ok := OptionNumber(text); ok {
		for _, o := range r.Options {
			if o.N == n {
				return pick(n)
			}
		}
	}
	switch word {
	case "yes", "y", "approve", "✅":
		if o, ok := ApproveOption(r); ok {
			return pick(o.N)
		}
	case "no", "n", "reject", "❌":
		for _, o := range r.Options {
			if o.Deny {
				return pick(o.N)
			}
		}
	}
	if r.FreeText && text != "" {
		return Answer{ID: r.ID, Text: text, By: ByBuzz, At: time.Now().UTC()}, true
	}
	return Answer{}, false
}

// canonical is root with symlinks resolved, so two spellings of one root
// match; the clean path when it does not resolve.
func canonical(root string) string {
	if root == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		return resolved
	}
	return filepath.Clean(root)
}

// createExclusive writes v whole to <sub>/<id>.json unless that file
// exists: the content goes to a temp file first and is hard-linked into
// place, so the link either creates the complete file or fails.
func createExclusive(sub, id string, v any) (bool, error) {
	if !idRe.MatchString(id) {
		return false, fmt.Errorf("dialog id %q is not one NewID mints", id)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return false, err
	}
	return linkExclusive(sub, id+".json", raw)
}

// linkExclusive writes raw to sub/name whole: false when sub/name exists.
func linkExclusive(sub, name string, raw []byte) (bool, error) {
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(sub, "."+name+".tmp-*")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Link(tmp.Name(), filepath.Join(sub, name)); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	_ = fsq.SyncDir(sub)
	return true, nil
}

func readID(dir, sub, id string, v any) (bool, error) {
	if !idRe.MatchString(id) {
		return false, fmt.Errorf("dialog id %q is not one NewID mints", id)
	}
	return readJSON(filepath.Join(dir, sub, id+".json"), v)
}

func readJSON(path string, v any) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxFileBytes))
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return false, err
	}
	return true, nil
}
