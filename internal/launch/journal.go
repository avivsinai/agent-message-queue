package launch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	JournalVersion  = 1
	journalFilename = "journal.json"
)

// Physical identities that persisted launch state records are read through
// these, so a test can stand in for the device renumbering of a reboot.
var stableTreeIdentity = fsq.StableTreeIdentity
var stableTreeIdentityInfo = fsq.StableTreeIdentityInfo
var stableFileIdentityInfo = fsq.StableFileIdentityInfo

type JournalPhase string

const (
	JournalIntent  JournalPhase = "intent"
	JournalCreated JournalPhase = "created"
)

// LaunchJournal is a recovery transaction, not a launcher binding. A resource
// recorded here is never owned or adoptable until a backend proves its live
// identity or a matching authoritative binding already exists.
type LaunchJournal struct {
	BootID           string                 `json:"boot_id,omitempty"`
	Version          int                    `json:"version"`
	Phase            JournalPhase           `json:"phase"`
	ProjectIdentity  string                 `json:"project_identity"`
	RootIdentity     string                 `json:"root_identity"`
	ProjectPhysical  string                 `json:"project_physical_identity,omitempty"`
	RootPhysical     string                 `json:"root_physical_identity,omitempty"`
	Session          string                 `json:"session"`
	Backend          string                 `json:"backend"`
	Profile          string                 `json:"profile"`
	HostIdentity     string                 `json:"host_identity"`
	InstanceIdentity string                 `json:"instance_identity"`
	RosterDigest     string                 `json:"roster_digest"`
	PlanDigest       string                 `json:"plan_digest"`
	LaunchNonce      string                 `json:"launch_nonce"`
	CreatedAt        time.Time              `json:"created_at"`
	Plan             Plan                   `json:"plan"`
	Agents           []AgentReconcileResult `json:"agents"`
	Conversations    []ConversationRecord   `json:"conversations"`
	Binding          *BindingRecord         `json:"binding,omitempty"`
	JoinBinding      *BindingRecord         `json:"join_binding,omitempty"`
	JoinDeltas       []JoinDelta            `json:"join_deltas,omitempty"`
	// JoinKept lists, sorted, the seats a join left untouched; a replay never
	// rewrites their conversation record or execution ticket.
	JoinKept []string `json:"join_kept,omitempty"`
	// JoinNeighbors are the panes that AMQ does not own in a Rex tab that the
	// joined layout shares, as they were before the join opened its first pane.
	JoinNeighbors       []string          `json:"join_neighbors,omitempty"`
	Placement           PlacementPreview  `json:"placement,omitempty"`
	ConsultantHighWater int               `json:"consultant_high_water,omitempty"`
	CallerContext       map[string]string `json:"caller_context,omitempty"`
	ApprovePi           bool              `json:"approve_pi,omitempty"`
	// CandidateBinding is an immutable backend marker for an exact resource
	// discovered before reconciliation can publish the created phase.
	CandidateBinding *BindingRecord     `json:"candidate_binding,omitempty"`
	GhosttySeat      *ghosttySeatIntent `json:"ghostty_seat,omitempty"`
	RexSeat          *rexSeatIntent     `json:"rex_seat,omitempty"`
	SeatOp           *SeatOpIntent      `json:"seat_op,omitempty"`
}

const (
	SeatOpReplace              = "replace"
	SeatOpRemove               = "remove"
	SeatOpPhaseIntent          = "intent"
	SeatOpPhaseMutated         = "mutated"
	SeatOpPhaseSettlingAbsent  = "settling_absent"
	SeatSettlementAbandon      = "abandon_failed"
	SeatSettlementSettleAbsent = "settle_absent"
)

// MarshalJSON keeps CLI-only reporting out of the durable recovery format.
func (record LaunchJournal) MarshalJSON() ([]byte, error) {
	type journal LaunchJournal
	out := journal(record)
	out.Agents = slices.Clone(record.Agents)
	for i := range out.Agents {
		out.Agents[i].PhoneLink = nil
	}
	return json.Marshal(out)
}

// SeatOpIntent records a crash-safe single-seat operation journal (Path B
// vanished-pane replacement and Phase: "settling_absent" settlement).
type SeatOpIntent struct {
	Operation         string              `json:"operation"`
	Handle            string              `json:"handle"`
	Phase             string              `json:"phase"`
	Baseline          BindingRecord       `json:"baseline"`
	PriorTicket       *ExecutionTicket    `json:"prior_ticket,omitempty"`
	PriorConversation *ConversationRecord `json:"prior_conversation,omitempty"`
	TargetRevision    string              `json:"target_revision"`
	SeatNonce         string              `json:"seat_nonce,omitempty"`
	OldResource       string              `json:"old_resource"`
	NewResource       string              `json:"new_resource,omitempty"`
	CandidateBinding  *BindingRecord      `json:"candidate_binding,omitempty"`
	Settlement        *SeatOpSettlement   `json:"settlement,omitempty"`
	TrustDigest       string              `json:"trust_digest,omitempty"`
	KeepConversation  bool                `json:"keep_conversation,omitempty"`
	Dispatched        bool                `json:"dispatched,omitempty"`
	OldStillOpen      bool                `json:"old_still_open,omitempty"`
	// TabNeighbors are the panes that AMQ does not own in the tab of a Rex
	// layout that shares it, read before the replace was dispatched.
	TabNeighbors []string `json:"tab_neighbors,omitempty"`
}

// SeatOpSettlement records the exact chosen outcome before the first mutation
// of Phase: "settling_absent", governing dry-run, apply, and crash retry.
type SeatOpSettlement struct {
	Disposition    string         `json:"disposition"`
	BindingAbsent  bool           `json:"binding_absent,omitempty"`
	SettledBinding *BindingRecord `json:"settled_binding,omitempty"`
}

func (s *SeatOpIntent) validate(j LaunchJournal) error {
	if s.Operation != SeatOpReplace && s.Operation != SeatOpRemove {
		return fmt.Errorf("unsupported seat operation %q", s.Operation)
	}
	if err := fsq.ValidateHandle(s.Handle); err != nil {
		return fmt.Errorf("seat operation handle: %w", err)
	}
	switch s.Phase {
	case SeatOpPhaseIntent, SeatOpPhaseMutated, SeatOpPhaseSettlingAbsent:
	default:
		return fmt.Errorf("unsupported seat operation phase %q", s.Phase)
	}
	if err := s.Baseline.Validate(); err != nil {
		return fmt.Errorf("seat operation baseline binding: %w", err)
	}
	if s.Baseline.Backend != j.Backend || s.Baseline.Profile != j.Profile ||
		s.Baseline.HostIdentity != j.HostIdentity || s.Baseline.InstanceIdentity != j.InstanceIdentity {
		return fmt.Errorf("seat operation baseline context does not match journal")
	}
	if !validUUID(s.TargetRevision) || s.TargetRevision == s.Baseline.EffectiveGeneration() {
		return fmt.Errorf("seat operation requires a distinct target revision")
	}
	if strings.TrimSpace(s.OldResource) == "" {
		return fmt.Errorf("seat operation old resource is required")
	}
	if s.PriorTicket != nil {
		if s.PriorTicket.Handle != s.Handle || s.PriorTicket.RecoveryAttempt != nil {
			return fmt.Errorf("invalid seat operation prior ticket")
		}
		if err := s.PriorTicket.Validate(); err != nil {
			return fmt.Errorf("seat operation prior ticket: %w", err)
		}
	}
	if s.PriorConversation != nil {
		if s.PriorConversation.Handle != s.Handle {
			return fmt.Errorf("invalid seat operation prior conversation")
		}
		if err := s.PriorConversation.Validate(); err != nil {
			return fmt.Errorf("seat operation prior conversation: %w", err)
		}
	}
	if s.OldStillOpen && (s.Operation != SeatOpReplace || s.Phase != SeatOpPhaseMutated || j.Backend != LauncherRex) {
		return fmt.Errorf("old_still_open is only valid on mutated Rex seat replace journals")
	}
	if s.Operation == SeatOpRemove {
		if s.KeepConversation {
			return fmt.Errorf("seat remove journal must not keep a conversation")
		}
		return s.validateRemove(j)
	}
	if !validUUID(s.SeatNonce) || s.SeatNonce != j.LaunchNonce {
		return fmt.Errorf("seat operation nonce must match journal launch nonce")
	}
	switch s.Phase {
	case SeatOpPhaseIntent:
		if !validDigest(s.TrustDigest) {
			return fmt.Errorf("intent seat operation requires a valid trust digest")
		}
		if s.NewResource != "" || s.CandidateBinding != nil || s.Settlement != nil {
			return fmt.Errorf("intent seat operation must not carry mutated or settlement state")
		}
	case SeatOpPhaseMutated:
		if !validDigest(s.TrustDigest) {
			return fmt.Errorf("mutated seat operation requires a valid trust digest")
		}
		if strings.TrimSpace(s.NewResource) == "" || (s.NewResource == s.OldResource && j.Backend != LauncherGhostty) {
			return fmt.Errorf("mutated seat operation requires a distinct new resource")
		}
		if s.CandidateBinding == nil {
			return fmt.Errorf("mutated seat operation requires candidate_binding")
		}
		if err := s.CandidateBinding.Validate(); err != nil {
			return fmt.Errorf("seat operation candidate binding: %w", err)
		}
		if s.CandidateBinding.LaunchNonce != s.Baseline.LaunchNonce || s.CandidateBinding.Revision != s.TargetRevision {
			return fmt.Errorf("seat operation candidate binding generation mismatch")
		}
		if res, count := findBoundResource(*s.CandidateBinding, s.Handle); count != 1 || res.OpaqueID != s.NewResource {
			return fmt.Errorf("seat operation candidate binding does not bind new resource for %s", s.Handle)
		}
		if s.Settlement != nil {
			return fmt.Errorf("mutated seat operation must not carry settlement")
		}
	case SeatOpPhaseSettlingAbsent:
		if s.CandidateBinding != nil {
			return fmt.Errorf("settling_absent seat operation must not carry candidate_binding")
		}
		if s.Settlement == nil {
			return fmt.Errorf("settling_absent seat operation requires settlement")
		}
		if s.Settlement.Disposition != SeatSettlementAbandon && s.Settlement.Disposition != SeatSettlementSettleAbsent {
			return fmt.Errorf("invalid seat operation settlement disposition %q", s.Settlement.Disposition)
		}
		if s.Settlement.BindingAbsent {
			if s.Settlement.SettledBinding != nil {
				return fmt.Errorf("sole-seat binding_absent settlement must not include settled_binding")
			}
		} else {
			if s.Settlement.SettledBinding == nil {
				return fmt.Errorf("sibling settlement requires settled_binding")
			}
			if err := s.Settlement.SettledBinding.Validate(); err != nil {
				return fmt.Errorf("seat operation settled binding: %w", err)
			}
			if s.Settlement.SettledBinding.LaunchNonce != s.Baseline.LaunchNonce || s.Settlement.SettledBinding.Revision != s.TargetRevision {
				return fmt.Errorf("seat operation settled binding generation mismatch")
			}
		}
	}
	return nil
}

func (s *SeatOpIntent) validateRemove(j LaunchJournal) error {
	if s.SeatNonce != "" || s.TrustDigest != "" || s.NewResource != "" || s.PriorConversation != nil || s.Settlement != nil {
		return fmt.Errorf("seat remove journal must not carry replace-only fields")
	}
	if s.TargetRevision != j.LaunchNonce {
		return fmt.Errorf("seat remove target revision must match journal launch nonce")
	}
	if res, count := findBoundResource(s.Baseline, s.Handle); count != 1 || res.OpaqueID != s.OldResource {
		return fmt.Errorf("seat remove baseline does not bind old resource for %s", s.Handle)
	}
	if len(siblingHandlesSorted(s.Baseline, s.Handle)) == 0 {
		return fmt.Errorf("seat remove baseline must retain at least one surviving sibling")
	}
	switch s.Phase {
	case SeatOpPhaseIntent:
		if s.CandidateBinding != nil {
			return fmt.Errorf("intent seat remove must not carry candidate_binding")
		}
	case SeatOpPhaseMutated:
		if s.CandidateBinding == nil {
			return fmt.Errorf("mutated seat remove requires candidate_binding")
		}
		if err := s.CandidateBinding.Validate(); err != nil {
			return fmt.Errorf("seat remove candidate binding: %w", err)
		}
		expected := buildSeatRemoveCandidateBinding(s.Baseline, s.Handle, s.TargetRevision)
		if !reflect.DeepEqual(*s.CandidateBinding, expected) {
			return fmt.Errorf("seat remove candidate binding does not match baseline minus %s", s.Handle)
		}
	default:
		return fmt.Errorf("unsupported seat remove phase %q", s.Phase)
	}
	return nil
}

// JoinDelta is the durable proof for one terminal added to an existing managed
// layout. Its layout identity is checked before the next mutation.
type JoinDelta struct {
	Handle       string `json:"handle"`
	SessionID    string `json:"session_id"`
	SessionName  string `json:"session_name"`
	SessionNonce string `json:"session_nonce"`
	Epoch        string `json:"epoch,omitempty"`
	WindowID     string `json:"window_id"`
	PaneID       string `json:"pane_id"`
}

func (record LaunchJournal) Validate() error {
	if record.ConsultantHighWater < 0 {
		return fmt.Errorf("consultant high-water mark must not be negative")
	}
	if record.Version != JournalVersion {
		return fmt.Errorf("unsupported launch journal version %d", record.Version)
	}
	if record.Phase != JournalIntent && record.Phase != JournalCreated {
		return fmt.Errorf("invalid launch journal phase %q", record.Phase)
	}
	for name, value := range map[string]string{
		"project identity": record.ProjectIdentity, "root identity": record.RootIdentity,
		"session": record.Session, "backend": record.Backend, "profile": record.Profile,
		"host identity": record.HostIdentity, "instance identity": record.InstanceIdentity,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s is required", name)
		}
	}
	if !filepath.IsAbs(record.ProjectIdentity) || filepath.Clean(record.ProjectIdentity) != record.ProjectIdentity {
		return fmt.Errorf("project identity must be a canonical absolute path")
	}
	if !filepath.IsAbs(record.RootIdentity) || filepath.Clean(record.RootIdentity) != record.RootIdentity {
		return fmt.Errorf("root identity must be a canonical absolute path")
	}
	if strings.TrimSpace(record.ProjectPhysical) == "" || strings.TrimSpace(record.RootPhysical) == "" {
		return fmt.Errorf("launch journal physical identities are required")
	}
	if !canonicalSessionPattern.MatchString(record.Session) || strings.HasPrefix(record.Session, "-") {
		return fmt.Errorf("invalid launch journal session %q", record.Session)
	}
	if err := validateOptionalPlacement(record.Placement); err != nil {
		return fmt.Errorf("launch journal placement: %w", err)
	}
	if err := ValidateCallerContext(record.CallerContext); err != nil {
		return err
	}
	if record.JoinBinding == nil && len(record.JoinDeltas) != 0 {
		return fmt.Errorf("launch journal join deltas require a join binding")
	}
	if record.JoinBinding == nil && len(record.JoinKept) != 0 {
		return fmt.Errorf("launch journal kept seats require a join binding")
	}
	if record.JoinBinding == nil && len(record.JoinNeighbors) != 0 {
		return fmt.Errorf("launch journal join neighbors require a join binding")
	}
	if record.JoinBinding != nil {
		if err := record.JoinBinding.Validate(); err != nil {
			return fmt.Errorf("launch journal join binding: %w", err)
		}
		if record.JoinBinding.Backend != record.Backend || record.JoinBinding.Profile != record.Profile ||
			record.JoinBinding.HostIdentity != record.HostIdentity || record.JoinBinding.InstanceIdentity != record.InstanceIdentity {
			return fmt.Errorf("launch journal join binding context does not match")
		}
		seenJoinHandles := make(map[string]struct{}, len(record.JoinDeltas))
		for i, delta := range record.JoinDeltas {
			if err := fsq.ValidateHandle(delta.Handle); err != nil {
				return fmt.Errorf("launch journal join delta %d: %w", i, err)
			}
			if _, ok := seenJoinHandles[delta.Handle]; ok {
				return fmt.Errorf("duplicate launch journal join delta handle %q", delta.Handle)
			}
			seenJoinHandles[delta.Handle] = struct{}{}
		}
		switch record.Backend {
		case LauncherTMux:
			sessionID, sessionName, err := parseTmuxSessionResource(*record.JoinBinding)
			expectedSessionName, nameErr := tmuxSessionName(record.ProjectIdentity, record.Session)
			if err != nil || nameErr != nil || sessionName != expectedSessionName {
				return fmt.Errorf("launch journal join binding session does not match")
			}
			epoch := parseTmuxEpoch(*record.JoinBinding)
			for _, delta := range record.JoinDeltas {
				if delta.SessionID != sessionID || delta.SessionName != sessionName || delta.SessionNonce != record.JoinBinding.LaunchNonce ||
					delta.Epoch != epoch || delta.WindowID == "" || !tmuxPaneID(delta.PaneID) {
					return fmt.Errorf("launch journal join delta %q identity does not match its binding", delta.Handle)
				}
			}
		case LauncherRex:
			windowID, nonce, err := parseRexWindowResource(*record.JoinBinding)
			if err != nil || nonce != record.JoinBinding.LaunchNonce {
				return fmt.Errorf("launch journal join binding tab does not match")
			}
			for _, delta := range record.JoinDeltas {
				if delta != rexJoinDelta(delta.Handle, nonce, windowID, delta.PaneID) || !validUUID(delta.PaneID) {
					return fmt.Errorf("launch journal join delta %q identity does not match its binding", delta.Handle)
				}
			}
		case LauncherGhostty:
			windowID, nonce, err := parseGhosttyWindowResource(*record.JoinBinding)
			if err != nil || nonce != record.JoinBinding.LaunchNonce {
				return fmt.Errorf("launch journal join binding window does not match")
			}
			for _, delta := range record.JoinDeltas {
				if delta != ghosttyJoinDelta(delta.Handle, nonce, windowID, delta.PaneID) || !validUUID(delta.PaneID) {
					return fmt.Errorf("launch journal join delta %q identity does not match its binding", delta.Handle)
				}
			}
		default:
			return fmt.Errorf("launch journal join backend %q is unsupported", record.Backend)
		}
	}
	if !validUUID(record.LaunchNonce) {
		return fmt.Errorf("launch journal nonce must be a UUID")
	}
	if record.CreatedAt.IsZero() || record.CreatedAt.Location() != time.UTC {
		return fmt.Errorf("launch journal creation time must be UTC")
	}
	if record.SeatOp != nil {
		if record.GhosttySeat != nil || record.RexSeat != nil || record.JoinBinding != nil ||
			record.Binding != nil || record.CandidateBinding != nil || len(record.Agents) != 0 || len(record.Conversations) != 0 {
			return fmt.Errorf("seat operation journal must not carry launch plan state")
		}
		return record.SeatOp.validate(record)
	}
	decodedRoster, err := hex.DecodeString(record.RosterDigest)
	if err != nil || len(decodedRoster) != sha256.Size {
		return fmt.Errorf("launch journal roster digest must be SHA-256")
	}
	decodedPlan, err := hex.DecodeString(strings.TrimPrefix(record.PlanDigest, "sha256:"))
	if !strings.HasPrefix(record.PlanDigest, "sha256:") || err != nil || len(decodedPlan) != sha256.Size {
		return fmt.Errorf("launch journal plan digest must be SHA-256")
	}
	if err := record.Plan.Validate(); err != nil {
		return fmt.Errorf("launch journal plan: %w", err)
	}
	digest, err := record.Plan.SemanticDigest()
	if err != nil {
		return err
	}
	if digest != record.PlanDigest {
		return fmt.Errorf("launch journal plan digest mismatch")
	}
	if len(record.Agents) == 0 || len(record.Agents) != len(record.Plan.Agents) || len(record.Conversations) != len(record.Plan.Agents) {
		return fmt.Errorf("launch journal roster lengths do not match")
	}
	agentHandles := make(map[string]struct{}, len(record.Agents))
	for i, agent := range record.Agents {
		if err := fsq.ValidateHandle(agent.Handle); err != nil {
			return fmt.Errorf("launch journal result %d: %w", i, err)
		}
		if _, ok := agentHandles[agent.Handle]; ok {
			return fmt.Errorf("duplicate launch journal result handle %q", agent.Handle)
		}
		agentHandles[agent.Handle] = struct{}{}
	}
	seen := make(map[string]struct{}, len(record.Plan.Agents))
	for i, plan := range record.Plan.Agents {
		if plan.LaunchNonce != record.LaunchNonce || record.Conversations[i].Handle != plan.Handle {
			return fmt.Errorf("launch journal agent %d does not match its plan", i)
		}
		if _, ok := agentHandles[plan.Handle]; !ok {
			return fmt.Errorf("launch journal plan handle %q has no result", plan.Handle)
		}
		if err := record.Conversations[i].Validate(); err != nil {
			return fmt.Errorf("launch journal conversation %q: %w", plan.Handle, err)
		}
		conversation := record.Conversations[i]
		if conversation.State == CapturePending && conversation.LaunchNonce != record.LaunchNonce {
			return fmt.Errorf("launch journal pending conversation %q has a different nonce", plan.Handle)
		}
		if conversation.State == CaptureReady && plan.ConversationID != "" && plan.ConversationID != conversation.Identity.ID {
			return fmt.Errorf("launch journal resume identity for %q does not match its conversation", plan.Handle)
		}
		if _, ok := seen[plan.Handle]; ok {
			return fmt.Errorf("duplicate launch journal handle %q", plan.Handle)
		}
		seen[plan.Handle] = struct{}{}
	}
	seenKept := make(map[string]struct{}, len(record.JoinKept))
	for _, handle := range record.JoinKept {
		if _, planned := seen[handle]; !planned {
			return fmt.Errorf("launch journal kept seat %q is not a planned handle", handle)
		}
		if _, dup := seenKept[handle]; dup {
			return fmt.Errorf("duplicate launch journal kept seat %q", handle)
		}
		seenKept[handle] = struct{}{}
		for _, delta := range record.JoinDeltas {
			if delta.Handle == handle {
				return fmt.Errorf("launch journal kept seat %q has a join delta", handle)
			}
		}
	}
	intents := record.seatIntents()
	if len(intents) > 1 {
		return fmt.Errorf("launch journal holds two seat recoveries")
	}
	if len(intents) == 1 {
		return intents[0].validate(record)
	}
	if record.Phase == JournalIntent {
		if record.Binding != nil {
			return fmt.Errorf("intent journal must not contain a binding")
		}
		if record.CandidateBinding != nil {
			if err := record.CandidateBinding.Validate(); err != nil {
				return fmt.Errorf("intent journal candidate binding: %w", err)
			}
			if !journalMatchesBinding(record, *record.CandidateBinding) {
				return fmt.Errorf("intent journal candidate binding does not match its launch generation")
			}
		}
		return nil
	}
	if record.CandidateBinding != nil {
		return fmt.Errorf("created journal must not retain candidate binding")
	}
	if record.Binding == nil {
		return fmt.Errorf("created journal requires a binding")
	}
	if err := record.Binding.Validate(); err != nil {
		return fmt.Errorf("created journal binding: %w", err)
	}
	if !journalMatchesBinding(record, *record.Binding) {
		return fmt.Errorf("created journal binding does not match its launch generation")
	}
	return nil
}

func NewLaunchJournal(request ReconcileRequest, backend string, detect DetectResult, plan Plan, planDigest, nonce string, agents []AgentReconcileResult, conversations []ConversationRecord, now time.Time) (LaunchJournal, error) {
	// Runtime diagnostics are excluded from JSON and must not affect the
	// in-memory journal comparison either.
	plan.Agents = slices.Clone(plan.Agents)
	for i := range plan.Agents {
		plan.Agents[i].SeatStatusWarning = ""
	}
	projectIdentity, err := canonicalIdentity(request.ProjectRoot)
	if err != nil {
		return LaunchJournal{}, fmt.Errorf("resolve project identity: %w", err)
	}
	rootIdentity, err := canonicalIdentity(request.Root.Base())
	if err != nil {
		return LaunchJournal{}, fmt.Errorf("resolve session root identity: %w", err)
	}
	rosterDigest, err := projectConfigDigest(request.Config)
	if err != nil {
		return LaunchJournal{}, err
	}
	preview, err := ResolvePlacement(backend, request.Placement)
	if err != nil {
		return LaunchJournal{}, err
	}
	record := LaunchJournal{
		Version: JournalVersion, Phase: JournalIntent, ProjectIdentity: projectIdentity,
		RootIdentity: rootIdentity, Session: request.Session, Backend: backend,
		Profile: detect.Profile.Identity(), HostIdentity: detect.HostIdentity,
		InstanceIdentity: detect.InstanceIdentity, RosterDigest: rosterDigest,
		PlanDigest: planDigest, LaunchNonce: nonce, CreatedAt: now.UTC(), Plan: plan,
		Agents: slices.Clone(agents), Conversations: slices.Clone(conversations),
		Placement:           preview,
		ConsultantHighWater: request.consultantHighWater,
		CallerContext:       cloneCallerContext(request.CallerContext),
		ApprovePi:           request.ApprovePi,
	}
	for i := range record.Agents {
		record.Agents[i].Warning = ""
	}
	record.ProjectPhysical, err = stableTreeIdentity(projectIdentity)
	if err != nil {
		return LaunchJournal{}, fmt.Errorf("resolve project physical identity: %w", err)
	}
	record.RootPhysical, err = stableTreeIdentityInfo(request.Root.FileInfo())
	if err != nil {
		return LaunchJournal{}, fmt.Errorf("resolve session root physical identity: %w", err)
	}
	if err := record.Validate(); err != nil {
		return LaunchJournal{}, err
	}
	return record, nil
}

func (record LaunchJournal) ValidateRequest(request ReconcileRequest) error {
	projectIdentity, err := canonicalIdentity(request.ProjectRoot)
	if err != nil {
		return err
	}
	rootIdentity, err := canonicalIdentity(request.Root.Base())
	if err != nil {
		return err
	}
	rosterDigest, err := projectConfigDigest(request.Config)
	if err != nil {
		return err
	}
	if record.ProjectIdentity != projectIdentity || record.RootIdentity != rootIdentity || record.Session != request.Session {
		return fmt.Errorf("launch journal belongs to a different project or session root")
	}
	projectPhysical, err := stableTreeIdentity(projectIdentity)
	if err != nil {
		return fmt.Errorf("resolve project physical identity: %w", err)
	}
	rootPhysical, err := stableTreeIdentityInfo(request.Root.FileInfo())
	if err != nil {
		return fmt.Errorf("resolve session root physical identity: %w", err)
	}
	if !fsq.SamePersistedTreeIdentity(record.ProjectPhysical, projectPhysical) ||
		!fsq.SamePersistedTreeIdentity(record.RootPhysical, rootPhysical) {
		return fmt.Errorf("launch journal physical project or session root changed")
	}
	if record.RosterDigest != rosterDigest {
		return fmt.Errorf("launch journal roster changed since resource creation")
	}
	if !reflect.DeepEqual(record.CallerContext, request.CallerContext) {
		return fmt.Errorf("launch journal caller context changed")
	}
	if record.ApprovePi != request.ApprovePi {
		return fmt.Errorf("launch journal pi approval changed")
	}
	if err := journalPlacementMatches(record, request); err != nil {
		return err
	}
	seenExecution := make(map[string]struct{}, len(record.Plan.Agents))
	for _, agent := range record.Plan.Agents {
		seenExecution[agent.Handle] = struct{}{}
		options, ok := request.ExecutionOptions[agent.Handle]
		if !ok {
			if !executionOptionsOnlyName(agent.Execution) {
				return fmt.Errorf("launch journal execution options changed for %q", agent.Handle)
			}
			continue
		}
		// Named is deliberately not part of execution-option identity: its effect
		// is the --name argv element, which the plan and trust digests already
		// cover. Keeping it out preserves legacy journal bindings and V1 comparisons.
		expected := CanonicalExecutionOptions(agent.Execution)
		actual := CanonicalExecutionOptions(&options)
		expected.Named = false
		actual.Named = false
		if !reflect.DeepEqual(expected, actual) {
			return fmt.Errorf("launch journal execution options changed for %q", agent.Handle)
		}
	}
	for handle := range request.ExecutionOptions {
		if _, ok := seenExecution[handle]; !ok {
			return fmt.Errorf("launch journal has no execution options carrier for %q", handle)
		}
	}
	return nil
}

func executionOptionsOnlyName(options *PrepareExecutionOptions) bool {
	// Named is deliberately not part of execution-option identity: its effect is
	// the --name argv element, which the plan and trust digests already cover.
	if options == nil {
		return true
	}
	return !options.RequireWake && !options.NoGitignore &&
		(options.WakeMode == "" || options.WakeMode == "enabled") && options.AuditReason == "" &&
		(options.InjectorMode == "" || options.InjectorMode == "none") && options.InjectorVia == "" &&
		len(options.InjectorArgs) == 0 && len(options.SymphonyEvents) == 0 && options.SymphonyWorkspaceKey == ""
}

func writeJournalReplacing(root *fsq.DeliveryRoot, lease *Lease, record LaunchJournal, expected []byte) error {
	if expected != nil {
		current, err := root.ReadFile(filepath.Join(bindingDirectory, journalFilename))
		if err != nil {
			return err
		}
		if !bytes.Equal(current, expected) {
			return fmt.Errorf("launch journal changed before local write-ahead")
		}
	}
	return WriteJournal(root, lease, record)
}

func WriteJournal(root *fsq.DeliveryRoot, lease *Lease, record LaunchJournal) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if err := record.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	_, err = root.WriteFileAtomic(bindingDirectory, journalFilename, append(data, '\n'), 0o600)
	return err
}

func LoadJournal(root *fsq.DeliveryRoot) (LaunchJournal, error) {
	record, _, err := loadJournalWithBytes(root)
	return record, err
}

func loadJournalWithBytes(root *fsq.DeliveryRoot) (LaunchJournal, []byte, error) {
	record, data, err := readJournalUnvalidated(root)
	if err != nil {
		return LaunchJournal{}, nil, err
	}
	if err := record.Validate(); err != nil {
		return LaunchJournal{}, nil, err
	}
	return record, data, nil
}

// readJournalUnvalidated reads exactly the journal shape accepted by
// amq cleanup --launch-journal, without semantic launch validation.
func readJournalUnvalidated(root *fsq.DeliveryRoot) (LaunchJournal, []byte, error) {
	if root == nil {
		return LaunchJournal{}, nil, fmt.Errorf("missing pinned session root")
	}
	file, info, err := root.OpenRegularNoFollow(filepath.Join(bindingDirectory, journalFilename))
	if err != nil {
		return LaunchJournal{}, nil, err
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 {
		return LaunchJournal{}, nil, fmt.Errorf("launch journal permissions are %04o, want 0600", info.Mode().Perm())
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return LaunchJournal{}, nil, err
	}
	var record LaunchJournal
	if err := decodeStrict(data, &record); err != nil {
		return LaunchJournal{}, nil, fmt.Errorf("decode launch journal: %w", err)
	}
	return record, data, nil
}

func ClearJournal(root *fsq.DeliveryRoot, lease *Lease, expected LaunchJournal) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	current, err := LoadJournal(root)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current, expected) {
		return fmt.Errorf("launch journal changed before clear")
	}
	return root.Remove(filepath.Join(bindingDirectory, journalFilename))
}

// ClearJournalRaw removes a journal after an exact byte-for-byte compare. It
// is reserved for operator cleanup of a journal whose semantic validation
// fails, while retaining the same lease and replacement guard as ClearJournal.
func ClearJournalRaw(root *fsq.DeliveryRoot, lease *Lease, expected []byte) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	current, err := root.ReadFile(filepath.Join(bindingDirectory, journalFilename))
	if err != nil {
		return err
	}
	if !bytes.Equal(current, expected) {
		return fmt.Errorf("launch journal changed before clear")
	}
	return root.Remove(filepath.Join(bindingDirectory, journalFilename))
}

func JournalPath(sessionRoot string) string {
	return filepath.Join(sessionRoot, bindingDirectory, journalFilename)
}

func validateOptionalPlacement(preview PlacementPreview) error {
	if preview.Requested == nil && preview.Effective.Target == "" && preview.Effective.Layout == "" {
		return nil
	}
	if err := preview.Effective.Validate(); err != nil {
		return err
	}
	if preview.Requested != nil {
		return preview.Requested.Validate()
	}
	return nil
}

func journalPlacementMatches(record LaunchJournal, request ReconcileRequest) error {
	legacy := record.Placement.Requested == nil && record.Placement.Effective.Target == ""
	if legacy {
		if request.Placement != nil {
			return fmt.Errorf("launch journal placement changed since resource creation")
		}
		return nil
	}
	got, err := ResolvePlacement(record.Backend, request.Placement)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(got, record.Placement) {
		return fmt.Errorf("launch journal placement changed since resource creation")
	}
	return nil
}

func journalMatchesBinding(journal LaunchJournal, binding BindingRecord) bool {
	launchNonce := journal.LaunchNonce
	if journal.JoinBinding != nil {
		launchNonce = journal.JoinBinding.LaunchNonce
	}
	return binding.Backend == journal.Backend && binding.Profile == journal.Profile &&
		binding.HostIdentity == journal.HostIdentity && binding.InstanceIdentity == journal.InstanceIdentity &&
		binding.LaunchNonce == launchNonce && reflect.DeepEqual(binding.CallerContext, journal.CallerContext)
}

func canonicalIdentity(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

func projectConfigDigest(config ProjectConfig) (string, error) {
	if err := config.Validate(); err != nil {
		return "", err
	}
	var err error
	config, err = config.withConsultantAgents()
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(config.executionDeclaration())
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func loadOptionalJournalWithBytes(root *fsq.DeliveryRoot) (LaunchJournal, []byte, bool, error) {
	record, data, err := loadJournalWithBytes(root)
	if errors.Is(err, os.ErrNotExist) {
		return LaunchJournal{}, nil, false, nil
	}
	return record, data, err == nil, err
}

func loadOptionalJournal(root *fsq.DeliveryRoot) (LaunchJournal, bool, error) {
	record, err := LoadJournal(root)
	if errors.Is(err, os.ErrNotExist) {
		return LaunchJournal{}, false, nil
	}
	return record, err == nil, err
}
