// Package instruction projects immutable owner messages as owner evidence and
// instructions. It never treats a message kind, reserved handle or status reply
// as owner-channel provenance.
package instruction

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	CaptureSchema   = 1
	CaptureContext  = "owner_input"
	captureType     = "terminal_prompt"
	ChannelTerminal = "terminal"
)

var (
	ErrNotFound     = errors.New("owner instruction not found")
	ErrNotOwner     = errors.New("message is not from the reserved owner mailbox")
	ErrNotRecord    = errors.New("owner message is not an instruction or terminal capture")
	ErrNoProof      = errors.New("owner provenance is not recorded")
	ErrInvalidProof = errors.New("owner provenance is invalid")
)

// Source is the channel evidence attached by a native terminal adapter. These
// are facts about the adapter report, not a cryptographic owner signature.
type Source struct {
	Channel       string `json:"channel"`
	Harness       string `json:"harness"`
	NativeSession string `json:"native_session"`
	Seat          string `json:"seat"`
	RootNamespace string `json:"root_namespace"`
	TargetID      string `json:"target_id"`
	Instance      string `json:"instance"`
	EventID       string `json:"event_id"`
	Method        string `json:"method"`
}

// Capture is the evidence stored beside exact prompt words in a normal AMQ
// message. The body digest binds the attestation to those words, without
// treating the reserved sender handle as proof of origin.
type Capture struct {
	Schema     int    `json:"schema"`
	Type       string `json:"type"`
	CapturedAt string `json:"captured_at"`
	BodySHA256 string `json:"body_sha256"`
	Source     Source `json:"source"`
}

// Record is the immutable original words plus the separately derived type.
// Capture is evidence until an explicit later promoter changes its instruction
// classification; it is not an instruction merely because it was captured.
type Record struct {
	ID            string          `json:"id"`
	MessageID     string          `json:"message_id"`
	Namespace     string          `json:"namespace"`
	Type          string          `json:"type"`
	Words         string          `json:"words"`
	Created       string          `json:"created"`
	Kind          string          `json:"kind"`
	BodySHA256    string          `json:"body_sha256"`
	DisplayNumber string          `json:"display_number,omitempty"`
	DisplayStatus string          `json:"display_status,omitempty"`
	DisplayReason string          `json:"display_reason,omitempty"`
	Capture       *Capture        `json:"capture,omitempty"`
	Import        *ImportEvidence `json:"import,omitempty"`
}

// Verification is separate from classification. A legacy typed owner message
// can be a valid instruction but have no native origin evidence.
type Verification struct {
	Checked       bool   `json:"checked"`
	OwnerVerified bool   `json:"owner_verified"`
	State         string `json:"state"`
	Reason        string `json:"reason,omitempty"`
}

// Lookup reads exactly one owner message. namespace identifies its physical
// queue root; an empty namespace accepts the pinned root and returns it.
// Other owner records may be read from inbox copies, but native owner_input
// evidence is accepted only from the owner's outbox/sent.
func Lookup(root *fsq.DeliveryRoot, namespace, id string) (Record, error) {
	return lookup(root, namespace, id, false, thread.CollectNamedRoot)
}

// lookupSent accepts only the immutable record in the owner's outbox/sent.
// Inbox copies cannot establish that the owner originated the message.
func lookupSent(root *fsq.DeliveryRoot, namespace, id string) (Record, error) {
	return lookup(root, namespace, id, true, thread.CollectNamedRoot)
}

// LookupSentEntry returns the exact sent owner message, including its full
// immutable header context, for callers that must bind a projection to it.
func LookupSentEntry(root *fsq.DeliveryRoot, namespace, id string) (thread.Entry, error) {
	return lookupEntry(root, namespace, id, true, thread.CollectNamedRoot)
}

type namedRootCollector func(*fsq.DeliveryRoot, string, []string, []string, bool) ([]thread.Entry, error)

func lookup(root *fsq.DeliveryRoot, namespace, id string, sentOnly bool, collect namedRootCollector) (Record, error) {
	message, err := lookupEntry(root, namespace, id, sentOnly, collect)
	if err != nil {
		return Record{}, err
	}
	base := filepath.Clean(root.Base())
	var kind string
	var imported *ImportEvidence
	if _, claimed := message.Context[ImportContext]; claimed {
		imported, err = decodeImportEvidence(message)
		if err == nil {
			kind = imported.Record.RecordKind
		}
	} else {
		kind, err = classify(message)
	}
	if err != nil {
		return Record{}, err
	}
	out := Record{ID: base + "#" + id, MessageID: id, Namespace: base,
		Type: kind, Words: message.Body, Created: message.Created, Kind: message.Kind, BodySHA256: Digest(message.Body), Import: imported}
	if message.Kind == format.KindEvent {
		var c Capture
		if err := decodeCapture(message.Context, &c); err != nil {
			return Record{}, fmt.Errorf("%w: %v", ErrInvalidProof, err)
		}
		out.Capture = &c
	}
	return out, nil
}

func lookupEntry(root *fsq.DeliveryRoot, namespace, id string, sentOnly bool, collect namedRootCollector) (thread.Entry, error) {
	base := filepath.Clean(root.Base())
	if namespace != "" && filepath.Clean(namespace) != base {
		return thread.Entry{}, fmt.Errorf("instruction namespace %q does not match the pinned root", namespace)
	}
	if err := fsq.ValidateMessageFilename(id + ".md"); err != nil {
		return thread.Entry{}, fmt.Errorf("invalid owner message ID: %w", err)
	}
	var header format.Header
	found := false
	leaves := []fsq.MailboxLeaf{fsq.MailboxOutboxSent, fsq.MailboxInboxCur, fsq.MailboxInboxNew}
	if sentOnly {
		leaves = []fsq.MailboxLeaf{fsq.MailboxOutboxSent}
	}
	for _, leaf := range leaves {
		path := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, leaf), id+".md")
		h, err := format.ReadHeaderFileRoot(root, path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return thread.Entry{}, fmt.Errorf("read owner message: %w", err)
		}
		if h.ID != id {
			return thread.Entry{}, fmt.Errorf("owner message ID changed while being read")
		}
		header, found = h, true
		break
	}
	if !found {
		return thread.Entry{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	messages, err := collect(root, header.Thread, []string{thread.HumanHandle}, []string{id}, true)
	if err != nil {
		return thread.Entry{}, fmt.Errorf("read owner message copies: %w", err)
	}
	if len(messages) != 1 {
		return thread.Entry{}, fmt.Errorf("%w: got %d records", ErrNotFound, len(messages))
	}
	message := messages[0]
	if message.From != thread.HumanHandle || message.FromProject != "" {
		return thread.Entry{}, fmt.Errorf("%w: %s", ErrNotOwner, id)
	}
	if message.ContextError != "" {
		return thread.Entry{}, fmt.Errorf("%w: repeated context key %q", ErrInvalidProof, message.ContextError)
	}
	_, nativeClaim := message.Context[CaptureContext]
	_, importClaim := message.Context[ImportContext]
	if nativeClaim || importClaim {
		// Header selection and copy collection are separate reads. Bind native
		// or imported evidence to a complete outbox/sent copy, not to an earlier path.
		sent, err := format.ReadMessageFileRoot(root, filepath.Join("agents", thread.HumanHandle, string(fsq.MailboxOutboxSent), id+".md"))
		if errors.Is(err, fs.ErrNotExist) {
			if importClaim && !nativeClaim {
				return thread.Entry{}, fmt.Errorf("%w: imported evidence is outside owner outbox/sent", ErrInvalidProof)
			}
			return thread.Entry{}, fmt.Errorf("%w: native evidence is outside owner outbox/sent", ErrInvalidProof)
		}
		if err != nil {
			return thread.Entry{}, fmt.Errorf("%w: native evidence cannot be read: %v", ErrInvalidProof, err)
		}
		evidence := thread.EntryFromHeader(sent.Header)
		evidence.Body = sent.Body
		if !reflect.DeepEqual(message, evidence) {
			return thread.Entry{}, fmt.Errorf("%w: native evidence differs from owner outbox/sent", ErrInvalidProof)
		}
	}
	return message, nil
}

// DisplayKind is the single native-record rule shared by readers and alias
// allocation. Routed owner messages and non-record kinds receive no alias.
func DisplayKind(m thread.Entry) (displayid.Kind, bool) {
	if m.From != thread.HumanHandle || m.FromProject != "" {
		return "", false
	}
	switch m.Kind {
	case format.KindTodo:
		return displayid.KindOwnerRecord, true
	case format.KindDecision:
		standing := slices.Contains(m.Labels, "standing-order")
		withdrawn := slices.Contains(m.Labels, "standing-order-withdrawn")
		if standing && withdrawn {
			return "", false
		}
		if standing {
			return displayid.KindStandingOrder, true
		}
		return displayid.KindOwnerRecord, true
	case format.KindEvent:
		_, capture := m.Context[CaptureContext]
		return displayid.KindOwnerRecord, capture
	default:
		return "", false
	}
}

func classify(m thread.Entry) (string, error) {
	if m.ContextError != "" {
		return "", fmt.Errorf("%w: repeated context key %q", ErrInvalidProof, m.ContextError)
	}
	kind, ok := DisplayKind(m)
	if !ok {
		return "", ErrNotRecord
	}
	if m.Kind == format.KindEvent {
		return "terminal_capture", nil
	}
	if kind == displayid.KindStandingOrder {
		return "standing_order", nil
	}
	if m.Kind == format.KindTodo {
		return "instruction", nil
	}
	return "decision", nil
}

func decodeCapture(context map[string]any, out *Capture) error {
	raw, ok := context[CaptureContext]
	if !ok {
		return ErrNoProof
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return err
	}
	if out.Schema != CaptureSchema || out.Type != captureType {
		return fmt.Errorf("unsupported capture schema or type")
	}
	return nil
}

// Verify checks only source-fidelity facts bound to this exact original body.
// It does not decide approval or authority to execute anything.
func (r Record) Verify() Verification {
	v := Verification{Checked: true}
	if r.Import != nil {
		v.State = "imported_evidence"
		v.Reason = "historical import evidence is not native owner-channel proof"
		return v
	}
	if r.Capture == nil {
		v.State = "missing_provenance"
		v.Reason = "this owner message has no native terminal attestation"
		return v
	}
	c := r.Capture
	s := c.Source
	bad := func(reason string) Verification {
		v.State, v.Reason = "invalid_provenance", reason
		return v
	}
	if err := fsq.ValidateMessageFilename(s.EventID + ".md"); err != nil || s.EventID != r.MessageID {
		return bad("source event ID does not match the immutable message ID")
	}
	if filepath.Clean(s.RootNamespace) != filepath.Clean(r.Namespace) {
		return bad("source root does not match the instruction namespace")
	}
	if err := fsq.ValidateHandle(s.Seat); err != nil || s.Seat == thread.HumanHandle {
		return bad("owner-facing seat is missing or invalid")
	}
	if s.Channel != ChannelTerminal {
		return bad("source is not an owner terminal")
	}
	wantMethod, ok := captureSourceMethod(s.Harness)
	if !ok {
		return bad("unsupported source harness")
	}
	if s.Method != wantMethod {
		return bad("source method does not prove typed terminal input")
	}
	if s.NativeSession == "" || containsControl(s.NativeSession) || len(s.NativeSession) > 512 ||
		s.TargetID == "" || containsControl(s.TargetID) || len(s.TargetID) > 512 ||
		s.Instance == "" || containsControl(s.Instance) || len(s.Instance) > 512 {
		return bad("native session or bound terminal locator is missing or invalid")
	}
	captured, err := time.Parse(time.RFC3339Nano, c.CapturedAt)
	if err != nil {
		return bad("capture timestamp is not valid")
	}
	created, err := time.Parse(time.RFC3339Nano, r.Created)
	if err != nil || !captured.Equal(created) {
		return bad("capture timestamp does not match the immutable message")
	}
	if captured.After(time.Now().Add(time.Second)) {
		return bad("capture timestamp is in the future")
	}
	digest := sha256.Sum256([]byte(r.Words))
	if len(c.BodySHA256) != sha256.Size*2 || hex.EncodeToString(digest[:]) != c.BodySHA256 {
		return bad("exact words do not match the source digest")
	}
	v.OwnerVerified = true
	v.State = "verified_terminal"
	return v
}

func captureSourceMethod(harness string) (string, bool) {
	switch harness {
	case "claude", "agy", "codex":
		return "UserPromptSubmit", true
	case "pi":
		return "input.interactive", true
	default:
		return "", false
	}
}

func containsControl(s string) bool {
	for _, r := range s {
		if format.IsControl(r) {
			return true
		}
	}
	return false
}

// Digest identifies the exact stored body; it is not an owner signature.
func Digest(words string) string {
	d := sha256.Sum256([]byte(words))
	return hex.EncodeToString(d[:])
}

// QualifiedID returns the stable root-qualified message reference.
func QualifiedID(namespace, id string) string {
	return filepath.Clean(namespace) + "#" + id
}

// ParseID separates the existing root-qualified form without allowing a lone
// prefix or an alternate root to select the message.
func ParseID(value string) (namespace, id string, err error) {
	if !strings.Contains(value, "#") && value != "" {
		first, _ := utf8.DecodeRuneInString(value)
		last, _ := utf8.DecodeLastRuneInString(value)
		if unicode.IsSpace(first) || unicode.Is(unicode.Cf, first) || unicode.IsSpace(last) || unicode.Is(unicode.Cf, last) {
			return "", "", fmt.Errorf("canonical message ID has leading or trailing whitespace or format characters")
		}
	}
	if displayid.AliasIntent(value) {
		return "", "", fmt.Errorf("aliases are display-only; pass the canonical ID")
	}
	at := strings.LastIndexByte(value, '#')
	if at < 0 {
		return "", value, nil
	}
	if at == 0 || at == len(value)-1 {
		return "", "", fmt.Errorf("namespace and message ID must be nonempty")
	}
	if strings.Contains(value[:at], "#") {
		return "", "", fmt.Errorf("too many namespace separators")
	}
	return value[:at], value[at+1:], nil
}
