package actiongate

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
)

const (
	stateSchema  = 2
	statePath    = "extensions/actiongate/state.json"
	maxStateSize = 4 << 20
	maxAttempts  = 4096
)

// Status is the persisted lifecycle of one request. An approved request with
// complete directory evidence is reusable only after a failed execution and
// before its expiry. Incomplete evidence is one-time. Success is always spent.
type Status string

const (
	Pending  Status = "pending"
	Approved Status = "approved"
	Denied   Status = "denied"
	Expired  Status = "expired"
	Spent    Status = "spent"
)

// Request links one exact action fingerprint to its owner evidence and active
// execution attempt. Digest fields prevent raw tool input from entering the
// approval store or the fork used by the board.
type Request struct {
	ID                string     `json:"id"`
	Fingerprint       string     `json:"fingerprint"`
	ToolName          string     `json:"tool_name"`
	ToolDigest        string     `json:"tool_digest"`
	PolicyRevision    string     `json:"policy_revision"`
	Actor             string     `json:"actor"`
	BaseRoot          string     `json:"base_root,omitempty"`
	QueueSession      string     `json:"queue_session,omitempty"`
	HarnessSession    string     `json:"harness_session"`
	Harness           string     `json:"harness"`
	Action            string     `json:"action"`
	Target            string     `json:"target"`
	PullRequestTarget string     `json:"pull_request_target,omitempty"`
	PullRequestRepo   string     `json:"pull_request_repo,omitempty"`
	PullRequestHead   string     `json:"pull_request_head,omitempty"`
	RequestedAt       time.Time  `json:"requested_at"`
	ExpiresAt         time.Time  `json:"expires_at"`
	DecidedAt         *time.Time `json:"decided_at,omitempty"`
	SpentAt           *time.Time `json:"spent_at,omitempty"`
	Status            Status     `json:"status"`
	// ToolCallID is the original owner-dialog call. A retry keeps that
	// identity and writes its different call ID only into its new Attempt.
	ToolCallID           string `json:"tool_call_id"`
	Attempt              string `json:"attempt_id"`
	ActiveAttempt        string `json:"active_attempt_id,omitempty"`
	RequestedChannel     string `json:"requested_channel,omitempty"`
	OwnerPubKey          string `json:"owner_pubkey,omitempty"`
	AgentPubKey          string `json:"agent_pubkey,omitempty"`
	PermissionMode       string `json:"permission_mode,omitempty"`
	EvidenceChannel      string `json:"evidence_channel,omitempty"`
	OwnerKeyDigest       string `json:"owner_key_digest,omitempty"`
	OwnerChannel         string `json:"owner_channel,omitempty"`
	OwnerProofBy         string `json:"owner_proof_by,omitempty"`
	LinkCredentialDigest string `json:"link_credential_digest,omitempty"`
	LinkDocumentDigest   string `json:"link_document_digest,omitempty"`
	DialogBinding        string `json:"dialog_binding,omitempty"`
	DialogID             string `json:"dialog_id,omitempty"`
	DialogDigest         string `json:"dialog_digest,omitempty"`
	PrivateDecision      bool   `json:"private_decision,omitempty"`
	// DirectoryEvidenceIncomplete makes the owner decision one-time. Complete
	// verified directory evidence is required for failed-run reuse.
	DirectoryEvidenceIncomplete bool `json:"directory_evidence_incomplete,omitempty"`
}

// Attempt is the audit record for one execution attempt. It never contains
// command text, tool input, owner prose, or a claimed owner handle.
type Attempt struct {
	ID             string     `json:"id"`
	Request        string     `json:"request_id"`
	ToolCall       string     `json:"tool_call_id"`
	Actor          string     `json:"actor"`
	BaseRoot       string     `json:"base_root,omitempty"`
	QueueSession   string     `json:"queue_session,omitempty"`
	HarnessSession string     `json:"harness_session"`
	Harness        string     `json:"harness"`
	Action         string     `json:"action"`
	Target         string     `json:"target"`
	Decision       string     `json:"decision"`
	Channel        string     `json:"evidence_channel,omitempty"`
	PermissionMode string     `json:"permission_mode,omitempty"`
	Fingerprint    string     `json:"fingerprint"`
	ExpiresAt      time.Time  `json:"expires_at"`
	Started        time.Time  `json:"started_at"`
	Outcome        string     `json:"outcome,omitempty"`
	Finished       *time.Time `json:"finished_at,omitempty"`
	Reason         string     `json:"reason,omitempty"`
}

// State is kept in one atomic file so setting spent and its audit entry can
// never diverge. Attempts older than each transaction's cutoff are discarded.
type State struct {
	Schema   int                `json:"schema"`
	Requests map[string]Request `json:"requests"`
	Attempts []Attempt          `json:"attempts"`
}

func emptyState() State {
	return State{Schema: stateSchema, Requests: map[string]Request{}, Attempts: []Attempt{}}
}

func newID() (string, error) { return newGeneratedID("g-") }

func newAttemptID() (string, error) { return newGeneratedID("a-") }

func newGeneratedID(prefix string) (string, error) {
	var id [16]byte
	if _, err := io.ReadFull(rand.Reader, id[:]); err != nil {
		return "", fmt.Errorf("approval id: %w", err)
	}
	return prefix + hex.EncodeToString(id[:]), nil
}

func validGeneratedID(id, prefix string) bool {
	if len(id) != 34 || !strings.HasPrefix(id, prefix) {
		return false
	}
	digits := strings.TrimPrefix(id, prefix)
	if digits != strings.ToLower(digits) {
		return false
	}
	_, err := hex.DecodeString(digits)
	return err == nil
}

func validID(id string) bool {
	if len(id) == 0 || len(id) > 512 || !utf8.ValidString(id) || strings.TrimSpace(id) != id {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func digest(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && s == strings.ToLower(s)
}

func at(t time.Time) *time.Time {
	t = t.UTC()
	return &t
}

// StatusAt derives a view without changing audit state. Store.expire performs
// the audited no-result close for active attempts. This method alone never
// releases an active attempt or guesses its outcome.
func (r Request) StatusAt(now time.Time) Status {
	if (r.Status == Pending || r.Status == Approved) && r.ActiveAttempt == "" && !now.Before(r.ExpiresAt) {
		return Expired
	}
	return r.Status
}

func load(root *fsq.DeliveryRoot) (State, error) {
	f, _, err := root.OpenRegularNoFollow(statePath)
	if errors.Is(err, os.ErrNotExist) {
		return emptyState(), nil
	}
	if err != nil {
		return State{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return State{}, err
	}
	if info.Mode().Perm() != 0o600 || info.Size() > maxStateSize {
		return State{}, fmt.Errorf("approval state is not a private bounded file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxStateSize+1))
	if err != nil {
		return State{}, err
	}
	if len(data) > maxStateSize {
		return State{}, fmt.Errorf("approval state exceeds %d bytes", maxStateSize)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var s State
	if err := dec.Decode(&s); err != nil {
		return State{}, fmt.Errorf("decode approval state: %w", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return State{}, fmt.Errorf("trailing approval state")
	}
	retireLegacyRecords(&s)
	if err := s.Validate(); err != nil {
		return State{}, err
	}
	return s, nil
}

// retireLegacyRecords removes requests that predate newly required binding
// fields together with all their attempts. It keeps the rest of the store
// available. Nonempty malformed fields remain corruption and fail validation.
func retireLegacyRecords(s *State) {
	retired := map[string]bool{}
	for id, r := range s.Requests {
		legacy := r.ToolName == "" || r.DialogID != "" && r.DialogDigest == ""
		if r.Status == Approved && r.RequestedChannel != "external" && r.EvidenceChannel != "terminal" {
			legacy = legacy || r.OwnerKeyDigest == "" || r.OwnerChannel == "" || r.OwnerProofBy == "" ||
				r.OwnerProofBy == "link" && (r.LinkCredentialDigest == "" || r.LinkDocumentDigest == "")
		}
		if legacy {
			retired[id] = true
			delete(s.Requests, id)
		}
	}
	if len(retired) == 0 {
		return
	}
	kept := s.Attempts[:0]
	for _, attempt := range s.Attempts {
		if !retired[attempt.Request] {
			kept = append(kept, attempt)
		}
	}
	s.Attempts = kept
}

func (s *State) expire(now time.Time) error {
	for id, r := range s.Requests {
		if (r.Status == Pending || r.Status == Approved || r.Status == Expired) && !r.ExpiresAt.After(now) {
			if err := expireAtDeadline(s, r, now); err != nil {
				return err
			}
			continue
		}
		r.Status = r.StatusAt(now)
		s.Requests[id] = r
	}
	return nil
}

func (s *State) trim(cutoff time.Time) {
	// A request and all of its attempts retire together. Active attempts stay
	// linked. Closed requests, including undecided expired requests, retire
	// after the cutoff or when the attempt bound requires space.
	latest := make(map[string]time.Time, len(s.Requests))
	for id, r := range s.Requests {
		latest[id] = r.RequestedAt
	}
	counts := make(map[string]int, len(s.Requests))
	for _, attempt := range s.Attempts {
		counts[attempt.Request]++
		if attempt.Started.After(latest[attempt.Request]) {
			latest[attempt.Request] = attempt.Started
		}
		if attempt.Finished != nil && attempt.Finished.After(latest[attempt.Request]) {
			latest[attempt.Request] = *attempt.Finished
		}
	}
	type retirement struct {
		id       string
		activity time.Time
		attempts int
	}
	var candidates []retirement
	for id, r := range s.Requests {
		if r.ActiveAttempt != "" {
			continue
		}
		switch r.StatusAt(cutoff) {
		case Denied, Expired, Spent:
			candidates = append(candidates, retirement{id: id, activity: latest[id], attempts: counts[id]})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].activity.Equal(candidates[j].activity) {
			return candidates[i].id < candidates[j].id
		}
		return candidates[i].activity.Before(candidates[j].activity)
	})
	removeCount := max(0, len(s.Attempts)-maxAttempts)
	retired := make(map[string]bool)
	for _, candidate := range candidates {
		if removeCount <= 0 && !candidate.activity.Before(cutoff) {
			break
		}
		retired[candidate.id] = true
		removeCount -= candidate.attempts
		delete(s.Requests, candidate.id)
	}
	kept := s.Attempts[:0]
	for _, attempt := range s.Attempts {
		if !retired[attempt.Request] {
			kept = append(kept, attempt)
		}
	}
	s.Attempts = kept
}

func (s *State) save(root *fsq.DeliveryRoot) error {
	if err := s.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > maxStateSize {
		return fmt.Errorf("bounded approval state is full")
	}
	if _, err := writeStateAtomic(root, statePath, data); err != nil {
		return err
	}
	return nil
}

// Validate rejects a missing, inconsistent, or ambiguous approval instead of
// selecting one. Raw tool input is never involved in these checks.
func validEvidenceChannel(channel string) bool {
	return channel == "terminal" || channel == "buzz" || channel == "board" || channel == "overridden_after_deny"
}

func (s State) Validate() error {
	if s.Schema != stateSchema || s.Requests == nil || s.Attempts == nil || len(s.Attempts) > maxAttempts {
		return fmt.Errorf("invalid approval state schema or bounds")
	}
	ids := make(map[string]Attempt, len(s.Attempts))
	for _, a := range s.Attempts {
		if !validGeneratedID(a.ID, "a-") || !digest(a.Fingerprint) || !gate.ValidPermissionMode(a.PermissionMode) || a.ExpiresAt.IsZero() || a.Started.IsZero() ||
			!validID(a.ToolCall) || !validID(a.Actor) || !validSummary(a.Target) ||
			!validID(a.HarnessSession) || !validID(a.Harness) || len(a.Reason) > maxAuditReason ||
			!validOwnerTuple(a.Actor, RootScope{BaseRoot: a.BaseRoot, QueueSession: a.QueueSession}) ||
			(a.Decision != "ask" && a.Decision != "allow" && a.Decision != "deny") ||
			(a.Outcome != "" && a.Outcome != "failed" && a.Outcome != "spent" && a.Outcome != outcomeNoResult && a.Outcome != outcomeCanceled) ||
			(a.Finished == nil) != (a.Outcome == "") || a.Finished != nil && a.Finished.Before(a.Started) {
			return fmt.Errorf("invalid approval audit entry")
		}
		if len(a.ID) > 40 || utf8.RuneCountInString(a.Action) > maxSummary ||
			utf8.RuneCountInString(a.Reason) > maxAuditReason || a.Channel != "" && !validEvidenceChannel(a.Channel) {
			return fmt.Errorf("invalid bounded approval audit entry")
		}
		if _, exists := ids[a.ID]; exists {
			return fmt.Errorf("duplicate approval audit entry")
		}
		ids[a.ID] = a
		if a.ExpiresAt.Before(a.Started) {
			return fmt.Errorf("approval audit expiry precedes the attempt")
		}
	}
	reservations := make(map[string]int)
	for _, attempt := range s.Attempts {
		if attempt.Decision == "allow" {
			reservations[attempt.Request]++
		}
	}
	open := make(map[string]bool)
	active := make(map[string]bool)
	for id, r := range s.Requests {
		if id != r.ID || !validGeneratedID(id, "g-") || r.ToolName == "" || len(r.ToolName) > 160 || !gate.ValidPermissionMode(r.PermissionMode) || !digest(r.Fingerprint) ||
			!digest(r.PolicyRevision) || !digest(r.ToolDigest) || !validID(r.Actor) || !validID(r.HarnessSession) || !validID(r.Harness) ||
			!validOwnerTuple(r.Actor, RootScope{BaseRoot: r.BaseRoot, QueueSession: r.QueueSession}) ||
			!validID(r.ToolCallID) || r.RequestedAt.IsZero() || !r.ExpiresAt.After(r.RequestedAt) ||
			r.Action == "" || len(r.Action) > maxSummary || !validSummary(r.Target) ||
			r.PullRequestTarget != "" && !validSummary(r.PullRequestTarget) ||
			r.PullRequestRepo != "" && !validSummary(r.PullRequestRepo) ||
			r.PullRequestHead != "" && !gate.ValidPullRequestHead(r.PullRequestHead) {
			return fmt.Errorf("invalid approval request %q", id)
		}
		if r.DialogID != "" && !digest(r.DialogDigest) {
			return fmt.Errorf("approval request has no bound dialog content")
		}
		current, ok := ids[r.Attempt]
		// Only a retry after recorded owner approval may give the current
		// audit attempt a tool-call ID different from the original dialog call.
		if r.Status == Approved && r.RequestedChannel != "external" && r.EvidenceChannel != "terminal" {
			if !digest(r.OwnerKeyDigest) || r.OwnerChannel == "" || len(r.OwnerChannel) > 160 {
				return fmt.Errorf("approved request has no bound owner identity")
			}
			switch r.OwnerProofBy {
			case "buzz":
			case "link":
				if !digest(r.LinkCredentialDigest) || !digest(r.LinkDocumentDigest) {
					return fmt.Errorf("approved request has no bound owner identity")
				}
			case "board":
				if r.OwnerChannel != "board" || !r.PrivateDecision || r.LinkCredentialDigest != "" || r.LinkDocumentDigest != "" {
					return fmt.Errorf("approved request has incomplete board owner identity")
				}
			default:
				return fmt.Errorf("approved request has no bound owner identity")
			}
		}
		if !ok || current.Request != r.ID || current.ToolCall != r.ToolCallID && (r.DecidedAt == nil || !validEvidenceChannel(r.EvidenceChannel)) || current.Actor != r.Actor ||
			current.BaseRoot != r.BaseRoot || current.QueueSession != r.QueueSession || current.Harness != r.Harness || current.HarnessSession != r.HarnessSession || current.PermissionMode != r.PermissionMode || current.Fingerprint != r.Fingerprint {
			return fmt.Errorf("current audit attempt does not match the request")
		}
		if r.DecidedAt != nil && r.DecidedAt.Before(r.RequestedAt) {
			return fmt.Errorf("owner decision predates the request")
		}
		if r.Status == Approved || r.Status == Spent {
			if (r.EvidenceChannel == "buzz" || r.EvidenceChannel == "board") && (!validID(r.DialogBinding) || !validID(r.DialogID)) {
				return fmt.Errorf("owner approval has no bound owner dialog")
			}
			if (r.DialogBinding == "") != (r.DialogID == "") {
				return fmt.Errorf("terminal dialog reference is incomplete")
			}
			if r.DialogBinding != "" && (!validID(r.DialogBinding) || !validID(r.DialogID)) {
				return fmt.Errorf("terminal dialog reference is invalid")
			}
		}
		if r.RequestedChannel == "external" && (r.ToolName == "" || len(r.ToolName) > 160 || !gate.PermissionModeExternal(r.PermissionMode) ||
			!digest(r.OwnerPubKey) || !digest(r.AgentPubKey) || r.OwnerPubKey == r.AgentPubKey) {
			return fmt.Errorf("invalid external approval request %q", id)
		}
		switch r.Status {
		case Pending:
			if r.DecidedAt != nil || r.SpentAt != nil || r.ActiveAttempt != "" || r.EvidenceChannel != "" {
				return fmt.Errorf("pending request has a decision or execution")
			}
		case Approved:
			if r.DecidedAt == nil || r.SpentAt != nil || !validEvidenceChannel(r.EvidenceChannel) {
				return fmt.Errorf("approved request lacks owner evidence")
			}
		case Denied, Expired:
			if r.ActiveAttempt != "" || r.SpentAt != nil {
				return fmt.Errorf("inactive request has an execution attempt")
			}
			if r.Status == Expired && r.DecidedAt != nil && !validEvidenceChannel(r.EvidenceChannel) {
				return fmt.Errorf("expired request has invalid evidence")
			}
			if r.Status == Denied && r.DecidedAt != nil && r.EvidenceChannel != "" && !validEvidenceChannel(r.EvidenceChannel) {
				return fmt.Errorf("denied request has invalid evidence")
			}
		case Spent:
			if r.DecidedAt == nil || r.SpentAt == nil || r.ActiveAttempt != "" ||
				!validEvidenceChannel(r.EvidenceChannel) {
				return fmt.Errorf("spent request lacks owner evidence or has an execution")
			}
		default:
			return fmt.Errorf("unknown approval status")
		}
		if r.DecidedAt != nil && r.SpentAt != nil && r.SpentAt.Before(*r.DecidedAt) {
			return fmt.Errorf("approval timestamps are inconsistent")
		}
		if r.ActiveAttempt != "" {
			if r.Status != Approved || r.ActiveAttempt != r.Attempt {
				return fmt.Errorf("invalid active execution attempt")
			}
			a, exists := ids[r.ActiveAttempt]
			if !exists || a.Reason != "" || a.Decision != "allow" || a.Outcome != "" || active[r.Fingerprint] {
				return fmt.Errorf("active execution lacks its unique audit entry")
			}
			active[r.Fingerprint] = true
		}
		if (r.Status == Pending || r.Status == Approved) && reservations[r.ID] > maxExecutionsPerApproval {
			return fmt.Errorf("approval exceeds its execution reservation limit")
		}
		key := r.PolicyRevision + "\x00" + r.Fingerprint
		reusable := (r.Status == Pending || r.Status == Approved) && reservations[r.ID] < maxExecutionsPerApproval
		if reusable && open[key] {
			return fmt.Errorf("two reusable approvals exist for one fingerprint")
		}
		if reusable {
			open[key] = true
		}
	}
	return nil
}
