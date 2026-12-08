// Package manifest defines the companion adapter manifest: the single source
// of truth for which adapters a serve instance runs. The manifest lives at
// <AM_ROOT>/extensions/remote/manifest.json (per docs/adr-layer-extensions.md
// the extensions/<layer> directory is owned by the layer; the companion owns
// extensions/remote). The --manifest flag of serve and of claude
// install-approval-hook selects another path.
//
// Serve loads one snapshot at start, and that snapshot alone drives target
// attachment, the Buzz DM carriers and the relay configuration. Serve does
// not register targets from a re-read: attach adds a target to a running
// serve by writing the manifest and registering the adapter live, and a
// target absent from the manifest at the next start is not registered, so its
// live records reconcile as attachment_lost. At start, serve removes an
// entry whose factory proves its target ended (registry.ErrTargetGone), and
// detach removes the entry of the session it detaches (a running serve keeps
// that target until it restarts). While serve runs, the relay
// reloads its shares when the manifest bytes change (a changed relay url,
// relay_self or share entry still needs a restart), and the link set syncs
// its links when the manifest mtime changes. Every other command reads the
// manifest once per invocation.
//
// Flags (--fake, --codex-socket) APPEND to the manifest set. A target id
// present in both is a usage error (exit 2). The manifest never stores an
// epoch: the epoch is OBSERVED from the attachment's Inspect at attach time
// (ADR invariant 5), never read from the manifest. The fake's "epoch" field
// is test-only; the validator rejects it for any other kind.
package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// SchemaVersion is the manifest format version.
const SchemaVersion = 1

// Layer is the companion's extension-layer name. The companion owns
// extensions/remote, so the manifest at extensions/remote/manifest.json is a
// passive extension manifest with layer "remote" (the ADR layer contract that
// `amq doctor` validates).
const Layer = "remote"

// File is the top-level manifest document.
type File struct {
	SchemaVersion int       `json:"schema_version"`
	Layer         string    `json:"layer"`
	Adapters      []Adapter `json:"adapters"`
	// Relay is the optional Buzz relay surface. Absent means
	// no relay network traffic. It requires schema_version 2, so an older
	// binary refuses the file instead of silently ignoring the object.
	Relay *Relay `json:"relay,omitempty"`
	// Links are the servers this endpoint dials (amq.remote.link/1). Like
	// relay they need schema_version 2.
	Links []Link `json:"links,omitempty"`
}

// Link is one server this endpoint dials, and the bindings shared with it.
type Link struct {
	// Name names the link's state dir and CLI handle.
	Name string `json:"name"`
	// URL is the server's link socket: wss://, or ws:// to a loopback host.
	URL    string      `json:"url"`
	Shares []LinkShare `json:"shares"`
	// Events, when set, opts this link into streaming thin timeline events
	// (amq.remote.link.events_*). Requires schema_version 3, so an older binary
	// refuses the file instead of silently ignoring the block. Absent means
	// no event traffic on this link.
	Events *LinkEvents `json:"events,omitempty"`
}

// LinkEventsConfigVersion is the schema_version that may carry a link.events
// block.
const LinkEventsConfigVersion = 3

// LinkEvents configures one link's event-feed sink: which seats get the
// untrusted-data AMQ mail and on what cadence.
type LinkEvents struct {
	// Enabled controls the sink as a whole. With false, no subscription is
	// sent on connect and any running one is unsubscribed.
	Enabled bool `json:"enabled"`
	// BatchWindowSeconds is how long events spool before the batch flusher
	// writes one AMQ mail per matching seat. 0 means 60 (the design's default).
	BatchWindowSeconds int `json:"batch_window_s,omitempty"`
	// MaxEventsPerMail flushes a seat's queue early when it reaches this size.
	// 0 means 20. Bounded [1, 50].
	MaxEventsPerMail int `json:"max_events_per_mail,omitempty"`
	// Subscriptions enumerate the seats that receive ada-events mail, with
	// optional per-subscription filters. Union of filters across all
	// subscriptions is sent to Ada in events_subscribe/1; routing is local.
	Subscriptions []EventSubscription `json:"subscriptions"`
}

// EventSubscription is one seat allow-list entry for ada-events mail.
type EventSubscription struct {
	// To are the recipient seat handles (same-root, or handle@session).
	To []string `json:"to"`
	// Sources, Kinds, Actors narrow the subscription. Empty means no filter for
	// that dimension. Actor matching is case-insensitive.
	Sources []string `json:"sources,omitempty"`
	Kinds   []string `json:"kinds,omitempty"`
	Actors  []string `json:"actors,omitempty"`
	// Notify is "wake" (default) or "passive" per AMQ IsValidNotify.
	Notify string `json:"notify,omitempty"`
}

// LinkShare shares one named binding with a link.
type LinkShare struct {
	// Binding names an AMQ binding (amq-remote attach --self --link).
	Binding string `json:"binding"`
	// Consent is "passkey" (the server carries a task you signed) or
	// "local" (you also confirm it on this machine). It is the machine's
	// own policy, never taken from the server.
	Consent string `json:"consent"`
	// Tools names the server tool profile agents on this binding may call;
	// empty means none.
	Tools string `json:"tools,omitempty"`
	// Approvals is what the server sees when a task of this binding hits a
	// permission dialog: "link" shows the dialog to the server as the
	// task's interaction; "terminal" (the default, and the value of an
	// empty field) shows it nowhere over the link.
	Approvals string `json:"approvals,omitempty"`
}

// RelaySchemaVersion is the manifest version that may carry a relay object.
const RelaySchemaVersion = 2

// Approvals policy values of a link share.
const (
	// ApprovalsTerminal shows a task's permission dialog on the machine
	// only (the default, and the value of an empty field).
	ApprovalsTerminal = "terminal"
	// ApprovalsLink publishes the dialog to the server as the task's
	// interaction.
	ApprovalsLink = "link"
)

// Relay configures one relay endpoint and the sessions shared on it.
type Relay struct {
	// URL is wss://, or ws:// to a loopback host for in-process tests.
	URL string `json:"url"`
	// Self optionally pins the relay's NIP-11 self key, the key that signs
	// NIP-29 group membership. Unset, it is read from the relay's NIP-11
	// document on each connection.
	Self   string  `json:"relay_self,omitempty"`
	Shares []Share `json:"shares"`
}

// Share binds one enrolled body (keys/<session>) to exactly one declared
// adapter target. Surfaces beyond authentication (commands, activity) are
// refused until their slices ship, so the file can never claim a surface
// the binary does not have.
type Share struct {
	Target      string `json:"target"`
	Session     string `json:"session"`
	OwnerPubKey string `json:"owner_pubkey"`
	// DMChannelID is the owner's one-to-one private Buzz channel, bound
	// explicitly by the operator. Commands require it.
	DMChannelID string `json:"dm_channel_id,omitempty"`
	// NativeSessionID pins the harness session the operator approved for
	// sharing (the target's inspected native_session_id). Commands require
	// it; a different session under the same target is never shared by
	// inheritance, and serve never rewrites it.
	NativeSessionID string `json:"native_session_id,omitempty"`
	// MentionChannels are channels where an owner message that mentions the
	// body submits a request; its output goes to the DM channel, never to
	// the mentioning channel. Commands require dm_channel_id first.
	MentionChannels []string `json:"mention_channels,omitempty"`
	Commands        bool     `json:"commands,omitempty"`
	// MinEvidence is the submit evidence floor for requests from this
	// share: "admitted" (the default when empty) or "submitted", for a
	// target whose adapter proves delivery but not the start of the run.
	// The owner's result row says so while such a request runs.
	MinEvidence string `json:"min_evidence,omitempty"`
	// Presence publishes the body's kind 0 profile and kind 10100 status so
	// the owner's Buzz Desktop lists it. Name is the display name, published
	// in clear text; it must not carry a path or prompt data.
	Presence bool   `json:"presence,omitempty"`
	Name     string `json:"name,omitempty"`
	Activity bool   `json:"activity,omitempty"`
}

// Adapter is one adapter instance in the manifest.
type Adapter struct {
	// Kind names the factory: "fake", "codex", "pi", "claude".
	Kind string `json:"kind"`
	// Target is the target id; it is the manifest key and must be unique.
	Target string `json:"target"`
	// Epoch is test-only for the fake adapter; rejected for any other kind.
	// The live epoch is observed from Inspect at attach time, never from here.
	Epoch string `json:"epoch,omitempty"`
	// Config is the opaque adapter-specific configuration block.
	Config json.RawMessage `json:"config,omitempty"`
}

// DefaultPath returns the manifest path inside the companion's stateDir.
func DefaultPath(stateDir string) string {
	return filepath.Join(stateDir, "manifest.json")
}

// Load reads and validates the manifest at path. An empty or absent file
// yields a valid zero-adapter manifest (serve with no targets is legal).
func Load(path string) (File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return File{SchemaVersion: SchemaVersion, Layer: Layer}, nil
		}
		return File{}, fmt.Errorf("read manifest %s: %w", path, err)
	}
	var f File
	if err := json.Unmarshal(data, &f); err != nil {
		return File{}, fmt.Errorf("parse manifest %s: %w", path, err)
	}
	if f.SchemaVersion == 0 {
		f.SchemaVersion = SchemaVersion
	}
	if f.SchemaVersion != SchemaVersion && f.SchemaVersion != RelaySchemaVersion && f.SchemaVersion != LinkEventsConfigVersion {
		return File{}, fmt.Errorf("manifest schema_version %d, want %d, %d or %d", f.SchemaVersion, SchemaVersion, RelaySchemaVersion, LinkEventsConfigVersion)
	}
	// Layer defaults to "remote" in memory when absent. A non-empty layer
	// other than "remote" is a validation error (caught by Validate).
	if f.Layer == "" {
		f.Layer = Layer
	}
	if f.Relay != nil {
		if err := strictRelay(data); err != nil {
			return File{}, err
		}
	}
	if f.Links != nil {
		if err := strictLinks(data); err != nil {
			return File{}, err
		}
	}
	if err := Validate(f); err != nil {
		return File{}, err
	}
	return f, nil
}

// strictRelay re-decodes the relay object refusing unknown fields: a typo
// in a v2 relay or share field must be a usage error, never a silently
// ignored setting.
func strictRelay(data []byte) error {
	var top struct {
		Relay json.RawMessage `json:"relay"`
	}
	if err := json.Unmarshal(data, &top); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(top.Relay))
	dec.DisallowUnknownFields()
	var r Relay
	if err := dec.Decode(&r); err != nil {
		return &ErrInvalidRelay{Reason: err.Error()}
	}
	return nil
}

// strictLinks re-decodes the links refusing unknown fields, as strictRelay
// does for the relay object.
func strictLinks(data []byte) error {
	var top struct {
		Links json.RawMessage `json:"links"`
	}
	if err := json.Unmarshal(data, &top); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(top.Links))
	dec.DisallowUnknownFields()
	var links []Link
	if err := dec.Decode(&links); err != nil {
		return &ErrInvalidLink{Reason: err.Error()}
	}
	return nil
}

// ErrDuplicateTarget is returned when two adapters share a target id.
type ErrDuplicateTarget struct {
	Target string
}

func (e *ErrDuplicateTarget) Error() string {
	return fmt.Sprintf("duplicate target %q in manifest", e.Target)
}

// ErrEpochOnNonFake is returned when a non-fake adapter declares an epoch.
type ErrEpochOnNonFake struct {
	Target string
	Kind   string
}

func (e *ErrEpochOnNonFake) Error() string {
	return fmt.Sprintf("adapter %q (kind %q): epoch is test-only for fake and rejected for other kinds", e.Target, e.Kind)
}

// ErrWrongLayer is returned when the manifest's layer field is present but
// not "remote". A manifest without a layer field is valid (defaults to
// "remote" in memory); a layer field with any other value is a validation
// error.
type ErrWrongLayer struct {
	Layer string
}

func (e *ErrWrongLayer) Error() string {
	return "manifest: layer field must be \"remote\" or absent, got " + strconv.Quote(e.Layer)
}

// ErrMissingField is returned when an adapter entry lacks its target or kind.
type ErrMissingField struct {
	Field   string
	Context string
}

func (e *ErrMissingField) Error() string { return e.Field + " is required (" + e.Context + ")" }

// ErrInvalidTarget is returned when a manifest target id is not a
// protocol-valid opaque id. An entry Validate accepts must be addressable:
// the endpoint registers it and every CLI submit is checked against the same
// rule (protocol.validOpaque), so "sales team" is refused here instead of
// becoming a session no client could reach.
type ErrInvalidTarget struct {
	Target string
}

func (e *ErrInvalidTarget) Error() string {
	return "manifest: target " + strconv.Quote(e.Target) + " is not a valid target id (must be non-empty, at most " + strconv.Itoa(protocol.MaxOpaqueLen) + " bytes, characters [A-Za-z0-9_.:-])"
}

// ErrInvalidEpoch is returned when a fake adapter's test-only epoch is not a
// protocol-valid opaque epoch. The fake requires an epoch at submit time, so
// an empty epoch would produce an unusable session.
type ErrInvalidEpoch struct {
	Target string
	Epoch  string
}

func (e *ErrInvalidEpoch) Error() string {
	return "manifest: fake adapter " + strconv.Quote(e.Target) + " epoch " + strconv.Quote(e.Epoch) + " is not a valid epoch (must be non-empty, at most " + strconv.Itoa(protocol.MaxOpaqueLen) + " bytes, characters [A-Za-z0-9_.:-])"
}

// ValidationError is implemented by every manifest validation error so
// IsValidation can use a single errors.As check (the errors.Is version was
// always false against typed-nil pointers).
type ValidationError interface {
	error
	validationError()
}

func (*ErrDuplicateTarget) validationError() {}
func (*ErrEpochOnNonFake) validationError()  {}
func (*ErrWrongLayer) validationError()      {}
func (*ErrMissingField) validationError()    {}
func (*ErrInvalidTarget) validationError()   {}
func (*ErrInvalidEpoch) validationError()    {}

// IsValidation reports whether err is a manifest validation failure as
// opposed to a filesystem or parse failure. Validation failures are usage
// errors (exit 2); I/O and parse failures are not.
func IsValidation(err error) bool {
	var ve ValidationError
	return errors.As(err, &ve)
}

// Validate checks the manifest: layer defaults to "remote" when absent (a
// user-authored manifest without layer is valid); a non-empty layer other
// than "remote" is a validation error. No duplicate targets; target and kind
// required and protocol-valid (opaque grammar); fake requires a valid epoch;
// epoch only on fake.
func Validate(f File) error {
	if f.Layer != "" && f.Layer != Layer {
		return &ErrWrongLayer{Layer: f.Layer}
	}
	seen := make(map[string]bool, len(f.Adapters))
	for _, a := range f.Adapters {
		if a.Target == "" {
			return &ErrMissingField{Field: "target", Context: "adapter kind " + strconv.Quote(a.Kind)}
		}
		if !protocol.ValidTargetID(a.Target) {
			return &ErrInvalidTarget{Target: a.Target}
		}
		if seen[a.Target] {
			return &ErrDuplicateTarget{Target: a.Target}
		}
		seen[a.Target] = true
		if a.Kind == "" {
			return &ErrMissingField{Field: "kind", Context: "adapter target " + strconv.Quote(a.Target)}
		}
		if a.Kind == "fake" {
			if !protocol.ValidEpoch(a.Epoch) {
				return &ErrInvalidEpoch{Target: a.Target, Epoch: a.Epoch}
			}
		} else if a.Epoch != "" {
			return &ErrEpochOnNonFake{Target: a.Target, Kind: a.Kind}
		}
	}
	if err := validateRelay(f, seen); err != nil {
		return err
	}
	return validateLinks(f)
}

// ErrInvalidLink is a links entry that cannot be used as written.
type ErrInvalidLink struct{ Reason string }

func (e *ErrInvalidLink) Error() string { return "manifest links: " + e.Reason }

// ErrInvalidLink is a usage error like the other validation failures.
func (*ErrInvalidLink) validationError() {}

var (
	linkNameRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	toolProfileRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
)

// ValidLinkShare checks one share on its own: a binding name, a consent
// policy, a tool profile name and an approvals policy.
func ValidLinkShare(sh LinkShare) error {
	switch {
	case !validSession(sh.Binding):
		return fmt.Errorf("share binding %q must be one path component", sh.Binding)
	case sh.Consent != "passkey" && sh.Consent != "local":
		return fmt.Errorf("share %q consent must be passkey or local", sh.Binding)
	case sh.Tools != "" && !toolProfileRe.MatchString(sh.Tools):
		return fmt.Errorf("share %q tools %q is not a profile name", sh.Binding, sh.Tools)
	case sh.Approvals != "" && sh.Approvals != ApprovalsTerminal && sh.Approvals != ApprovalsLink:
		return fmt.Errorf("share %q approvals must be terminal or link", sh.Binding)
	}
	return nil
}

func validateLinks(f File) error {
	if len(f.Links) == 0 {
		return nil
	}
	if f.SchemaVersion != RelaySchemaVersion && f.SchemaVersion != LinkEventsConfigVersion {
		return &ErrInvalidLink{Reason: fmt.Sprintf("links need schema_version %d or %d", RelaySchemaVersion, LinkEventsConfigVersion)}
	}
	names := map[string]bool{}
	for _, l := range f.Links {
		switch {
		case !linkNameRe.MatchString(l.Name):
			return &ErrInvalidLink{Reason: fmt.Sprintf("link name %q: use 1-32 lowercase letters, digits, - or _", l.Name)}
		case names[l.Name]:
			return &ErrInvalidLink{Reason: fmt.Sprintf("link %q is declared twice", l.Name)}
		}
		if err := validRelayURL(l.URL); err != nil {
			return &ErrInvalidLink{Reason: fmt.Sprintf("link %q: %v", l.Name, err)}
		}
		names[l.Name] = true
		bound := map[string]bool{}
		for _, sh := range l.Shares {
			if bound[sh.Binding] {
				return &ErrInvalidLink{Reason: fmt.Sprintf("link %q: binding %q is shared twice", l.Name, sh.Binding)}
			}
			if err := ValidLinkShare(sh); err != nil {
				return &ErrInvalidLink{Reason: fmt.Sprintf("link %q: %v", l.Name, err)}
			}
			bound[sh.Binding] = true
		}
		if err := ValidLinkEvents(l, f.SchemaVersion); err != nil {
			return &ErrInvalidLink{Reason: fmt.Sprintf("link %q: %v", l.Name, err)}
		}
	}
	return nil
}

// Notify values a subscription's notify field may carry.
const (
	EventNotifyWake    = "wake"
	EventNotifyPassive = "passive"
)

// ValidLinkEvents validates one link's events block. It requires
// schema_version 3 so an older binary refuses the file instead of silently
// ignoring the block.
func ValidLinkEvents(l Link, schemaVersion int) error {
	e := l.Events
	if e == nil {
		return nil
	}
	if schemaVersion != LinkEventsConfigVersion {
		return fmt.Errorf("events need schema_version %d", LinkEventsConfigVersion)
	}
	if e.BatchWindowSeconds < 0 || e.BatchWindowSeconds > 3600 {
		return fmt.Errorf("events batch_window_s must be 0..3600")
	}
	if e.MaxEventsPerMail < 0 || e.MaxEventsPerMail > 50 {
		return fmt.Errorf("events max_events_per_mail must be 0..50")
	}
	if len(e.Subscriptions) == 0 && e.Enabled {
		return fmt.Errorf("events is enabled but declares no subscriptions")
	}
	for i, s := range e.Subscriptions {
		if len(s.To) == 0 {
			return fmt.Errorf("events subscription %d declares no recipients", i)
		}
		for _, h := range s.To {
			if !ValidEventRecipient(h) {
				return fmt.Errorf("events subscription %d: invalid recipient %q (want handle or handle@session)", i, h)
			}
		}
		switch s.Notify {
		case "", EventNotifyWake, EventNotifyPassive:
		default:
			return fmt.Errorf("events subscription %d: notify %q must be wake or passive", i, s.Notify)
		}
	}
	return nil
}

// eventRecipientRe is a handle with optional @session suffix, same alphabet
// as fsq.ValidateHandle plus an optional session segment.
var eventRecipientRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}(@[a-z0-9][a-z0-9_-]{0,62})?$`)

// ValidEventRecipient reports whether a seat handle looks valid (handle or
// handle@session). AMQ cross-project routing (handle@session@project) is
// resolved downstream by amqio.ReplyRouter.
func ValidEventRecipient(s string) bool { return eventRecipientRe.MatchString(s) }

// BatchWindowSecondsEffective is the configured window, defaulting to 60 s.
func (e *LinkEvents) BatchWindowSecondsEffective() int {
	if e.BatchWindowSeconds > 0 {
		return e.BatchWindowSeconds
	}
	return 60
}

// MaxEventsPerMailEffective is the configured per-seat cap, defaulting to 20.
func (e *LinkEvents) MaxEventsPerMailEffective() int {
	if e.MaxEventsPerMail > 0 {
		return e.MaxEventsPerMail
	}
	return 20
}

// ErrInvalidRelay is a relay object that cannot be used as written.
type ErrInvalidRelay struct{ Reason string }

func (e *ErrInvalidRelay) Error() string { return "manifest relay: " + e.Reason }

// ErrInvalidRelay is a usage error like the other validation failures.
func (*ErrInvalidRelay) validationError() {}

func validateRelay(f File, targets map[string]bool) error {
	r := f.Relay
	if r == nil {
		return nil
	}
	if f.SchemaVersion != RelaySchemaVersion {
		return &ErrInvalidRelay{Reason: fmt.Sprintf("a relay object needs schema_version %d", RelaySchemaVersion)}
	}
	if err := validRelayURL(r.URL); err != nil {
		return &ErrInvalidRelay{Reason: err.Error()}
	}
	if r.Self != "" && !validHex64(r.Self) {
		return &ErrInvalidRelay{Reason: "relay_self must be 64 lowercase hex"}
	}
	if len(r.Shares) == 0 {
		return &ErrInvalidRelay{Reason: "shares is empty"}
	}
	sessions, bound := map[string]bool{}, map[string]bool{}
	for _, sh := range r.Shares {
		switch {
		case !targets[sh.Target]:
			return &ErrInvalidRelay{Reason: fmt.Sprintf("share target %q is not a declared adapter", sh.Target)}
		case bound[sh.Target]:
			return &ErrInvalidRelay{Reason: fmt.Sprintf("target %q is shared twice", sh.Target)}
		case !validSession(sh.Session):
			return &ErrInvalidRelay{Reason: fmt.Sprintf("share session %q must be one path component", sh.Session)}
		case sessions[sh.Session]:
			return &ErrInvalidRelay{Reason: fmt.Sprintf("session %q is shared twice", sh.Session)}
		case !validHex64(sh.OwnerPubKey):
			return &ErrInvalidRelay{Reason: fmt.Sprintf("share %q owner_pubkey must be 64 lowercase hex", sh.Session)}
		case sh.Commands && sh.DMChannelID == "":
			return &ErrInvalidRelay{Reason: fmt.Sprintf("share %q: commands need dm_channel_id, the owner's private DM channel", sh.Session)}
		case sh.Commands && sh.NativeSessionID == "":
			return &ErrInvalidRelay{Reason: fmt.Sprintf("share %q: commands need native_session_id, the approved native session (see amq-remote inspect)", sh.Session)}
		case sh.Activity && sh.NativeSessionID == "":
			return &ErrInvalidRelay{Reason: fmt.Sprintf("share %q: activity needs native_session_id, the approved native session", sh.Session)}
		case sh.Presence && !validDisplayName(sh.Name):
			return &ErrInvalidRelay{Reason: fmt.Sprintf("share %q: presence needs a name of 1 to 64 printable characters with no path separator", sh.Session)}
		case sh.MinEvidence != "" && sh.MinEvidence != "admitted" && sh.MinEvidence != "submitted":
			return &ErrInvalidRelay{Reason: fmt.Sprintf("share %q: min_evidence must be admitted or submitted", sh.Session)}
		case len(sh.MentionChannels) > 0 && !sh.Commands:
			return &ErrInvalidRelay{Reason: fmt.Sprintf("share %q: mention_channels need commands", sh.Session)}
		case len(sh.MentionChannels) > maxMentionChannels:
			return &ErrInvalidRelay{Reason: fmt.Sprintf("share %q: at most %d mention_channels", sh.Session, maxMentionChannels)}
		}
		seen := map[string]bool{sh.DMChannelID: true}
		for _, ch := range sh.MentionChannels {
			if ch == "" || seen[ch] {
				return &ErrInvalidRelay{Reason: fmt.Sprintf("share %q: mention channel %q is empty, repeated, or the DM channel", sh.Session, ch)}
			}
			seen[ch] = true
		}
		bound[sh.Target], sessions[sh.Session] = true, true
	}
	return nil
}

// validDisplayName is a short printable name with no path separator, so a
// clear-text profile cannot leak a local path.
func validDisplayName(s string) bool {
	if s == "" || utf8.RuneCountInString(s) > 64 || strings.ContainsAny(s, "/\\") {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// maxMentionChannels bounds one share's mention subscription filter.
const maxMentionChannels = 16

func validSession(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}

func validHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ValidSocketURL accepts wss://, and ws:// only to a loopback host, with no
// userinfo: the rule for every socket the endpoint dials.
func ValidSocketURL(raw string) error { return validRelayURL(raw) }

// validRelayURL mirrors internal/relay.ValidateURL (kept here so the
// manifest package stays dependency-free): wss://, or ws:// to loopback,
// never userinfo.
func validRelayURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("url: %v", err)
	}
	if u.User != nil {
		return errors.New("url must not carry userinfo")
	}
	switch u.Scheme {
	case "wss":
		return nil
	case "ws":
		host := u.Hostname()
		if ip := net.ParseIP(host); (ip != nil && ip.IsLoopback()) || host == "localhost" {
			return nil
		}
		return errors.New("ws:// is allowed only to a loopback host; use wss://")
	default:
		return fmt.Errorf("url scheme %q: want wss://", u.Scheme)
	}
}

// withUnknownKeys encodes f, carrying over every top-level key of the file
// at path that this binary does not know. A newer binary may have written
// such a key (as `links` once was), and a rewrite must not drop it. Keys
// this binary knows are always f's own, so removing one stays possible.
func withUnknownKeys(path string, f File) ([]byte, error) {
	known, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(known, &out); err != nil {
		return nil, err
	}
	if prev, err := os.ReadFile(path); err == nil {
		var old map[string]json.RawMessage
		if json.Unmarshal(prev, &old) == nil {
			for k, v := range old {
				if !knownTopLevel[k] {
					out[k] = v
				}
			}
		}
	}
	return json.MarshalIndent(out, "", "  ")
}

// knownTopLevel lists the manifest keys this binary reads.
var knownTopLevel = map[string]bool{"schema_version": true, "layer": true, "adapters": true, "relay": true, "links": true}

// Write persists the manifest, filling the passive-manifest layer field
// ("remote", per the extensions/remote ownership) when unset. It creates the
// parent directory. Commands that edit the manifest (attach, detach, share,
// link) write it here; serve writes only the file it loaded, and only to
// remove an entry whose target ended. Flag entries (--fake, --codex-socket)
// are never written.
func Write(path string, f File) error {
	if f.SchemaVersion == 0 {
		f.SchemaVersion = SchemaVersion
	}
	if f.Layer == "" {
		f.Layer = Layer
	}
	data, err := withUnknownKeys(path, f)
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	fi, err := os.Lstat(path)
	if err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("manifest %s is a symlink; refusing", path)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("manifest %s: %w", path, err)
	}
	dir := filepath.Dir(path)
	if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), filepath.Base(path)), append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write manifest %s: %w", path, err)
	}
	return nil
}
