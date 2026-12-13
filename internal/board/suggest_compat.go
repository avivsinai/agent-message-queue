package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"
)

// Local-model suggestions were removed in this release. The Snapshot wire
// shape below is preserved so a 0.183.0 published snapshot still unmarshals
// into the same fields; the fields are never populated by new writes and
// never read by a runtime path. A few production-side helpers (digestValue,
// historyComplete, observeMessages, the model-attachment validators) are
// shared with the projection/journal and stay here.

// MessageObservation is the runtime per-message observation memo keystone.
// It predates the suggestion module and is shared by the snapshot journal.
type MessageObservation struct {
	AttemptFingerprint string    `json:"suggestion_attempt_fingerprint,omitempty"`
	FirstSeen          time.Time `json:"first_seen"`
	Bootstrap          bool      `json:"bootstrap"`
}

// EvidenceUnit names one span in one message.
type EvidenceUnit struct {
	ID         string `json:"id"`
	MessageKey string `json:"message_key"`
	Revision   string `json:"revision"`
	Field      string `json:"field"`
	Start      int    `json:"start"`
	End        int    `json:"end"`
	Quote      string `json:"quote"`
}

// SuggestionChoice is one interpretation of an evidence unit.
type SuggestionChoice struct {
	ID         string        `json:"id"`
	Kind       string        `json:"kind"`
	TaskID     string        `json:"task_id,omitempty"`
	Role       string        `json:"role,omitempty"`
	Outcome    *EvidenceUnit `json:"outcome,omitempty"`
	CurrentAsk *EvidenceUnit `json:"current_ask,omitempty"`
}

// SuggestionCandidate is one task an evidence unit may attach to.
type SuggestionCandidate struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	State       State    `json:"recorded_state"`
	Cancelled   bool     `json:"cancelled"`
	NotReported bool     `json:"not_reported"`
	Aliases     []string `json:"aliases"`
}

// SuggestionStatus is the one named state of a suggestion view.
type SuggestionStatus string

const (
	SuggestionNeedsReview SuggestionStatus = "needs_review"
	SuggestionInvalid     SuggestionStatus = "invalid"
	SuggestionStale       SuggestionStatus = "stale"
	SuggestionIgnored     SuggestionStatus = "ignored"
	SuggestionAdopted     SuggestionStatus = "adopted"
)

// Suggestion is one proposal plus its view state. Kept for old snapshots.
type Suggestion struct {
	Status     SuggestionStatus      `json:"status,omitempty"`
	Stale      bool                  `json:"stale"`
	Candidates []SuggestionCandidate `json:"candidates"`
	ID         string                `json:"id"`
	Unit       EvidenceUnit          `json:"unit"`
	Choices    []SuggestionChoice    `json:"choices"`
	Selected   []string              `json:"selected"`
	Ignored    bool                  `json:"ignored"`
	Adopted    bool                  `json:"adopted"`
	Commands   []Action              `json:"commands"`
}

// EpisodeContext is the retained/omitted message set the former model saw.
// Preserved because SuggestionAttempt.Context carries it on old snapshots.
type EpisodeContext struct {
	Messages               []Message `json:"messages"`
	RetainedThreadMessages int       `json:"retained_thread_messages"`
	Included               int       `json:"included"`
	Omitted                int       `json:"omitted"`
	Partial                bool      `json:"partial"`
	MissingRefs            []string  `json:"missing_refs"`
	Detail                 string    `json:"detail"`
}

// SuggestionAttempt is the persisted attempt state. Keep for old snapshots.
type SuggestionAttempt struct {
	Context     *EpisodeContext `json:"context,omitempty"`
	Fingerprint string          `json:"fingerprint"`
	MessageKey  string          `json:"message_key,omitempty"`
	Status      string          `json:"status"`
	Detail      string          `json:"detail"`
	At          time.Time       `json:"at"`
}

// SuggestionState is the persisted suggestion module state. Never written by
// new code; reads wire fields off an old snapshot and ignores them.
type SuggestionState struct {
	UserConfigured bool                  `json:"user_configured"`
	Candidates     []SuggestionCandidate `json:"candidates"`
	Units          []EvidenceUnit        `json:"units"`
	Expanded       bool                  `json:"expanded"`
	Config         SuggestionConfig      `json:"config"`
	Fingerprint    string                `json:"fingerprint"`
	Proposals      []Suggestion          `json:"proposals"`
	Attempt        SuggestionAttempt     `json:"latest_attempt"`
}

// SuggestionConfig carries the retired provider pins. The loader warns when
// an old board.json still names these keys.
type SuggestionConfig struct {
	Endpoint string `json:"endpoint"`
	Model    string `json:"model"`
	Digest   string `json:"digest"`
}

// ModelAttachment is the per-task row that records a suggestion whose
// interpretation a tracker accepted. Production-side validation in correct.go
// still uses it to refuse bad carry-over rows in an old snapshot.
type ModelAttachment struct {
	Unit         EvidenceUnit `json:"unit"`
	Role         string       `json:"role"`
	SuggestionID string       `json:"suggestion_id"`
}

// SuggestionAdoption is the retired adopt-request payload. Kept for wire
// compat so a 0.183.0 snapshot that carried one still reads.
type SuggestionAdoption struct {
	ID                 string   `json:"id"`
	Choices            []string `json:"choices"`
	ExpectedGeneration uint64   `json:"expected_generation"`
	Title              string   `json:"title,omitempty"`
	ConfirmIndependent bool     `json:"confirm_independent"`
}

// SuggestionProposal is retired alias for Suggestion.
type SuggestionProposal = Suggestion

// digestValue of a state gives a short hash used by the fingerprint and by
// evidence-unit validity checks. Used by the snapshot journal through
// requests.digest.
func digestValue(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// AMQHistoryPartial reports whether a present AMQ history input is incomplete.
func (s Snapshot) AMQHistoryPartial() bool {
	for _, nr := range s.Input.Results {
		if nr.Name == "amq-history" {
			return !historyComplete(s)
		}
	}
	return false
}

// historyComplete reports whether the amq-history input has no partial
// coverage. The journal uses it to mark the bootstrap baseline.
func historyComplete(s Snapshot) bool {
	for _, nr := range s.Input.Results {
		if nr.Name == "amq-history" {
			return nr.Result.Status == StatusOK && !nr.Result.Coverage.Partial()
		}
	}
	return false
}

// observeMessages records the first-seen clock per message. Journal-driven;
// the suggestion module no longer consults it.
func (s *Snapshot) observeMessages(now time.Time) {
	if s.Observations == nil {
		s.Observations = map[string]MessageObservation{}
	}
	for key := range s.Messages {
		if _, ok := s.Observations[key]; !ok {
			s.Observations[key] = MessageObservation{FirstSeen: now}
		}
	}
	if s.HistoryBaseline.IsZero() && historyComplete(*s) {
		s.HistoryBaseline = now
		for key, o := range s.Observations {
			o.Bootstrap = true
			s.Observations[key] = o
		}
	}
}

// validateModelBindings re-checks carry-over rows on an old snapshot. Kept
// because the snapshot.load path needs to refuse bad rows deterministically
// even though no new rows are produced.
func (s Snapshot) validateModelBindings() error {
	for _, task := range s.Tasks {
		for _, b := range task.ModelAttachments {
			if !unitValid(s, b.Unit) || !validAttachmentRole(b.Role) {
				return fmt.Errorf("model attachment evidence invalid for %s; recovery required", b.Unit.MessageKey)
			}
		}
	}
	return nil
}

func validAttachmentRole(role string) bool {
	switch role {
	case "request", "review", "blocker", "update", "evidence":
		return true
	}
	return false
}

// unitValid confirms a recorded evidence unit still matches its source
// message body.
func unitValid(s Snapshot, u EvidenceUnit) bool {
	m, ok := s.Messages[u.MessageKey]
	if !ok || m.EvidenceHash != u.Revision || u.Field != "body" || u.Start < 0 || u.End <= u.Start {
		return false
	}
	id := u.ID == "unit-"+digestValue(struct {
		Key, Revision, Field string
		Start, End           int
	}{u.MessageKey, u.Revision, u.Field, u.Start, u.End})[:32]
	if !id {
		return false
	}
	// On a view the quote is checked when a renderer selects this card.
	return s.evidence != nil || unitMatchesBody(u, m.Body)
}

func unitMatchesBody(u EvidenceUnit, body string) bool {
	if u.Start < 0 || u.End <= u.Start || u.End > len(body) {
		return false
	}
	return utf8.ValidString(body[:u.Start]) && utf8.ValidString(body[:u.End]) && body[u.Start:u.End] == u.Quote
}
