package actiongate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Call is a classified, fixed tool-call attempt. Facts and Match come from the
// pure gate helpers; ToolCallID comes from the harness, not from tool input.
type Call struct {
	Actor          string
	Policy         gate.Policy
	Facts          gate.Facts
	Match          gate.Result
	ToolCallID     string
	PermissionMode string
	OwnerPubKey    string
	AgentPubKey    string
}

// Authorization reports a request and its current attempt. A non-nil error
// never licenses execution: Decision is deny and Reason is a bounded category
// suitable for the harness decision object.
type Authorization struct {
	Decision    string    `json:"decision"`
	Action      string    `json:"action,omitempty"`
	Target      string    `json:"target,omitempty"`
	Reason      string    `json:"reason"`
	RequestID   string    `json:"request_id,omitempty"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	AttemptID   string    `json:"attempt_id,omitempty"`
	ExpiresAt   time.Time `json:"expires_at,omitempty"`
	Replayed    bool      `json:"-"`
}

func denied(reason string) (Authorization, error) {
	auth := Authorization{Decision: gate.Deny, Reason: reason}
	if reason == "" {
		auth.Reason = "approval state unavailable"
	}
	return auth, errors.New(auth.Reason)
}

// Store is bound to an already authorized delivery root. It never resolves a
// path from message data and it never creates a delivery root implicitly.
type Store struct {
	root     *fsq.DeliveryRoot
	scope    RootScope
	scopeErr error
	ctx      context.Context
}

// NewStore binds one already-authenticated root to its explicit queue scope.
// Native policy uses a zero RootScope; the native home is not queue membership.
func NewStore(root *fsq.DeliveryRoot, scope RootScope) *Store {
	s := &Store{root: root, scope: scope}
	s.scopeErr = s.validateRoot()
	return s
}

// Within returns the store bound to a caller that must answer before ctx ends.
// A transaction then stops waiting for the state lock, and it saves nothing
// after ctx ends: the caller has already refused that call.
func (s *Store) Within(ctx context.Context) *Store {
	if s == nil {
		return nil
	}
	bound := *s
	bound.ctx = ctx
	return &bound
}

func channelAvailable(channel string) bool {
	return channel == "terminal" || channel == "buzz" || channel == "external"
}

func requestFor(call Call, scope RootScope, revision, fp, toolDigest string) Request {
	request := Request{
		Fingerprint: fp, ToolName: call.Facts.ToolName, ToolDigest: toolDigest, PolicyRevision: revision,
		OwnerPubKey: call.OwnerPubKey, AgentPubKey: call.AgentPubKey,
		Actor: call.Actor, BaseRoot: scope.BaseRoot, QueueSession: scope.QueueSession,
		HarnessSession: call.Facts.Session, Harness: call.Facts.Harness,
		Action: call.Match.Action, Target: boundedSummary(call.Match.Target),
		ToolCallID: call.ToolCallID, PermissionMode: call.PermissionMode,
		DirectoryEvidenceIncomplete: incompleteDirectorySnapshot(call.Facts),
	}
	if call.Match.PullRequest != nil {
		request.PullRequestTarget = boundedSummary(call.Match.PullRequest.Target)
		request.PullRequestRepo = boundedSummary(call.Match.PullRequest.Repo)
		request.PullRequestHead = call.Match.PullRequest.Head
	}
	return request
}

// SHORTCUT: fixed cap of 3; make it configurable if real retries need more.
const maxExecutionsPerApproval = 3

const (
	outcomeNoResult = "no_result"
	outcomeCanceled = "canceled"
)

var errReadOnly = errors.New("read-only approval check")

// errRollback discards every state change of the transaction and returns the error.
var errRollback = errors.New("approval state change rolled back")

// The transaction expiry and retention clocks are the caller's transaction
// clock. This also ensures a board view and a live hook see the same TTL.
func (s *Store) transaction(now time.Time, apply func(*State) error) error {
	if s == nil || s.root == nil {
		return fmt.Errorf("approval root is unavailable")
	}
	if s.scopeErr != nil {
		return fmt.Errorf("approval root scope is invalid: %w", s.scopeErr)
	}
	admission, err := zapgate.Admit(s.root.Base())
	if err != nil {
		return err
	}
	defer admission.Release()
	hold := s.root.WithConfigLock
	if s.ctx != nil {
		hold = func(fn func(*fsq.DeliveryRoot) error) error {
			return s.root.WithConfigLockUntil(func() bool { return s.ctx.Err() != nil }, fn)
		}
	}
	return hold(func(root *fsq.DeliveryRoot) error {
		state, err := load(s.root)
		if err != nil {
			return err
		}
		if err := state.expire(now); err != nil {
			return err
		}
		applyErr := apply(&state)
		if errors.Is(applyErr, errReadOnly) {
			return nil
		}
		if errors.Is(applyErr, errRollback) {
			return applyErr
		}
		if s.ctx != nil && s.ctx.Err() != nil {
			return errors.Join(applyErr, fmt.Errorf("approval state was not saved: %w", s.ctx.Err()))
		}
		state.trim(now.Add(-7 * 24 * time.Hour))
		saveErr := state.save(s.root)
		return errors.Join(applyErr, saveErr)
	})
}

// Prepare validates the exact-step digest and reserves at most one execution
// per fingerprint. New requests ask, valid failed retries reuse their owner
// approval, and no new execution is allowed while another one is active.
func (s *Store) Prepare(call Call, now time.Time) (Authorization, error) {
	return s.prepare(call, now, nil)
}

// PrepareExternal reconciles signed external evidence and reserves an exact
// retry in the same state transaction. A nil verifier denies every approval.
func (s *Store) PrepareExternal(call Call, now time.Time, verifier ExternalApprovalVerifier) (Authorization, error) {
	if verifier == nil {
		return denied("external approval verifier is unavailable")
	}
	auth, err := s.prepare(call, now, verifier)
	if err == nil {
		return auth, nil
	}
	cause := strings.TrimPrefix(err.Error(), "approval state unavailable: ")
	refusal, refusalErr := s.refuseExternal(call, now, cause)
	if refusalErr != nil {
		return Authorization{Decision: gate.Deny, Reason: "approval state unavailable"}, errors.Join(err, refusalErr)
	}
	return refusal, nil
}

func (s *Store) prepare(call Call, now time.Time, external ExternalApprovalVerifier) (Authorization, error) {
	if s == nil || now.IsZero() || !validID(call.ToolCallID) {
		return denied("invalid tool-call metadata")
	}
	if call.Match.PullRequest != nil && (call.Facts.PullRequestTarget != call.Match.PullRequest.Target ||
		call.Facts.PullRequestRepo != call.Match.PullRequest.Repo || call.Facts.PullRequestHead != call.Match.PullRequest.Head) {
		return denied("pull request identity facts do not match")
	}
	revision, fp, toolDigest, err := fingerprintParts(call.Policy, call.Actor, s.scope, call.Facts)
	if err != nil {
		return denied("invalid approval fingerprint")
	}
	policy, _ := call.Policy.Normalize()
	if call.Match.Action == "" || call.Match.Decision != gate.Ask && call.Match.Decision != gate.Deny {
		return denied("no one-way action was classified")
	}
	var auth Authorization
	if err := s.transaction(now, func(state *State) error {
		for _, r := range state.Requests {
			if r.Fingerprint != fp {
				continue
			}
			// SHORTCUT: the policy revision is already in the fingerprint, so
			// restoring that exact policy within the TTL can reuse its failed
			// approval. Expire on policy transitions if that reuse is unwanted.
			timeExpired := (r.Status == Pending || r.Status == Approved ||
				r.Status == Expired && r.DecidedAt == nil && r.EvidenceChannel == "") && !r.ExpiresAt.After(now)
			if !timeExpired {
				continue
			}
			if err := expireAtDeadline(state, r, now); err != nil {
				return err
			}
		}
		// This lookup is the only stored-grant reuse path: failed-run retry
		// (including terminal native failure), identical-call reservation replay,
		// and signed external retry all pass through it. ResolveOwner replay can
		// return only the already-reserved attempt, never a new execution. The
		// current call also detects incomplete legacy records without the marker.
		// Expire incomplete evidence before any Approved selection, even without Finish.
		for _, r := range state.Requests {
			if r.Fingerprint == fp && r.Status == Approved && (r.DirectoryEvidenceIncomplete || incompleteDirectorySnapshot(call.Facts)) {
				if err := expireAtDeadline(state, r, now); err != nil {
					return err
				}
			}
		}
		var identityReplay *Request
		for _, r := range state.Requests {
			activeChanged := r.Fingerprint != fp && (r.Status == Pending || r.Status == Approved || r.Status == Denied)
			closed := r.Status == Expired || r.Status == Spent
			if !activeChanged && !closed || r.ToolDigest != toolDigest || r.Actor != call.Actor ||
				r.HarnessSession != call.Facts.Session || r.Harness != call.Facts.Harness ||
				!r.DirectoryEvidenceIncomplete && !incompleteDirectorySnapshot(call.Facts) {
				continue
			}
			attempt := state.attempt(r.Attempt)
			if attempt == nil {
				return fmt.Errorf("one-time approval has no current audit attempt")
			}
			if attempt.ToolCall != call.ToolCallID {
				continue
			}
			if identityReplay != nil {
				return fmt.Errorf("two one-time approvals match one completion identity")
			}
			copy := r
			identityReplay = &copy
		}
		if identityReplay != nil {
			// Stable completion identity precedes mutable fingerprint selection.
			// Only a fresh tool call may create another request.
			id, err := newAttemptID()
			if err != nil {
				return err
			}
			reason := "one-time approval replay requires a fresh tool call"
			a := appendAttempt(state, *identityReplay, call.ToolCallID, now, gate.Deny, reason, "", id)
			auth = Authorization{Decision: gate.Deny, Reason: reason, Action: identityReplay.Action, Target: identityReplay.Target,
				RequestID: identityReplay.ID, AttemptID: a.ID, Fingerprint: identityReplay.Fingerprint, ExpiresAt: identityReplay.ExpiresAt}
			return nil
		}
		if external != nil {
			decision, err := s.reconcileExternal(state, call, fp, now, external)
			if err != nil {
				return err
			}
			if decision != nil {
				auth = *decision
				return nil
			}
		}
		var selected *Request
		for _, r := range state.Requests {
			if r.PolicyRevision != revision || r.Fingerprint != fp || (r.Status != Pending && r.Status != Approved) {
				continue
			}
			if r.Status == Approved && r.ActiveAttempt == "" {
				executions := 0
				for _, attempt := range state.Attempts {
					if attempt.Request == r.ID && attempt.Decision == gate.Allow {
						executions++
					}
				}
				if executions >= maxExecutionsPerApproval {
					continue
				}
			}
			if r.Actor != call.Actor || r.HarnessSession != call.Facts.Session || r.Harness != call.Facts.Harness {
				return fmt.Errorf("approval identity mismatch")
			}
			if r.RequestedChannel == "external" && r.PermissionMode != call.PermissionMode {
				return fmt.Errorf("external approval permission mode changed")
			}
			selected = &r
			break
		}
		if selected != nil && selected.Status == Approved && (external == nil || selected.RequestedChannel != "external") &&
			(!gate.PermissionModeAsks(call.PermissionMode) || selected.PermissionMode != call.PermissionMode) {
			// The live hook mode, not a mode stored in the approval row, decides
			// whether a non-external row has a legal approval path. A mode switch also refuses reuse.
			auth, err = refuseApprovalReuse(state, *selected, call, fp, now, "approval not valid in the current permission mode")
			return err
		}
		if selected != nil && selected.Status == Approved && selected.RequestedChannel != "external" {
			reason := ""
			if selected.EvidenceChannel == "terminal" {
				current := state.attempt(selected.Attempt)
				if current == nil || current.Decision != gate.Allow || current.Channel != "terminal" {
					reason = "terminal approval evidence is invalid"
				}
				if reason == "" && selected.DialogID != "" {
					outcome, outcomeErr := readPublishedApprovalOutcome(selected.DialogBinding, selected.DialogID)
					switch {
					case errors.Is(outcomeErr, fs.ErrNotExist):
						reason = "owner approval outcome is missing"
					case outcomeErr != nil:
						log.Printf("actiongate: terminal approval outcome rejected: %v", outcomeErr)
						reason = "owner approval outcome is unavailable"
					case outcome.ID != selected.DialogID || outcome.Outcome != dialog.OutcomeAllowed && outcome.Outcome != dialog.OutcomeTerminal:
						reason = "owner approval outcome is not allowed"
					}
					if reason != "" {
						auth, err = refuseUnpublishedApproval(state, *selected, call, fp, now, reason)
						return err
					}
				}
			} else {
				proof, err := readOwnerDecisionForRequest(*selected)
				if err == nil {
					err = validateOwnerDecisionForRequest(proof, *selected)
				}
				switch {
				case err != nil:
					log.Printf("actiongate: owner approval evidence rejected: %v", err)
					reason = ownerEvidenceRefusalReason(err)
				case !proof.Approved:
					reason = "owner approval was revoked or denied"
				case proof.Channel != selected.EvidenceChannel:
					reason = "owner approval evidence channel changed"
				}
				if reason == "" {
					outcome, outcomeErr := readPublishedApprovalOutcome(selected.DialogBinding, selected.DialogID)
					switch {
					case errors.Is(outcomeErr, fs.ErrNotExist):
						reason = "owner approval outcome is missing"
					case outcomeErr != nil:
						log.Printf("actiongate: owner approval outcome rejected: %v", outcomeErr)
						reason = "owner approval outcome is unavailable"
					case outcome.ID != selected.DialogID || outcome.Outcome != dialog.OutcomeAllowed ||
						outcome.Label != proof.DecisionLabel || outcome.By != proof.OwnerProofBy:
						reason = "owner approval outcome is not allowed"
					}
					if reason != "" {
						auth, err = refuseUnpublishedApproval(state, *selected, call, fp, now, reason)
						return err
					}
				}
			}
			if reason != "" {
				auth, err = refuseApprovalReuse(state, *selected, call, fp, now, reason)
				return err
			}
		}
		if selected != nil && selected.Status == Approved && external != nil &&
			selected.RequestedChannel == "external" && selected.ToolCallID == call.ToolCallID {
			reason := "external approval requires a new tool-call ID"
			id, err := newAttemptID()
			if err != nil {
				return err
			}
			a := appendAttempt(state, *selected, call.ToolCallID, now, gate.Deny, reason, "", id)
			auth = Authorization{Decision: gate.Deny, Reason: reason, Action: selected.Action, Target: selected.Target,
				RequestID: selected.ID, Fingerprint: fp, ExpiresAt: selected.ExpiresAt, AttemptID: a.ID}
			return nil
		}
		if selected != nil && selected.Status == Approved {
			current := state.attempt(selected.Attempt)
			if current == nil {
				return fmt.Errorf("approved request has no current audit attempt")
			}
			if current.Finished != nil && now.Before(*current.Finished) {
				return fmt.Errorf("execution time predates the recorded attempt completion")
			}
		}
		if selected != nil && selected.Status == Pending && (external == nil || selected.RequestedChannel != "external") && !gate.PermissionModeAsks(call.PermissionMode) {
			auth, err = denyNoPromptApproval(state, *selected, call.ToolCallID, now)
			return err
		}
		if selected != nil && selected.Status == Pending && (external == nil || selected.RequestedChannel != "external") && selected.ToolCallID != call.ToolCallID {
			id, err := newAttemptID()
			if err != nil {
				return err
			}
			a := appendAttempt(state, *selected, call.ToolCallID, now, gate.Deny, "owner decision pending on another call", "", id)
			auth = Authorization{Decision: gate.Deny, Reason: "owner decision pending on another call", Action: selected.Action, Target: selected.Target,
				RequestID: selected.ID, AttemptID: a.ID, Fingerprint: fp, ExpiresAt: selected.ExpiresAt}
			return nil
		}
		if selected != nil && selected.ActiveAttempt != "" {
			active := state.attempt(selected.ActiveAttempt)
			if active == nil {
				return fmt.Errorf("active approval has no audit attempt")
			}
			if active.ToolCall != call.ToolCallID {
				id, err := newAttemptID()
				if err != nil {
					return err
				}
				a := appendAttempt(state, *selected, call.ToolCallID, now, gate.Deny, "execution already active", "", id)
				auth = Authorization{Decision: gate.Deny, Reason: "execution already active", Action: selected.Action, Target: selected.Target,
					RequestID: selected.ID, AttemptID: a.ID, Fingerprint: fp, ExpiresAt: selected.ExpiresAt}
				return nil
			}
			auth = Authorization{Decision: gate.Allow, Reason: "owner approval already reserved for this exact call", Action: selected.Action, Target: selected.Target,
				RequestID: selected.ID, AttemptID: selected.ActiveAttempt, Fingerprint: fp, ExpiresAt: selected.ExpiresAt}
			return nil
		}
		if selected != nil && selected.Status == Approved && selected.RequestedChannel == "external" && external != nil {
			ended, err := externalSessionEnded(*selected)
			if err != nil {
				return fmt.Errorf("external approval binding: %w", err)
			}
			if ended {
				if err := expireAtDeadline(state, *selected, now); err != nil {
					return err
				}
				auth = Authorization{Decision: gate.Deny, Reason: "external approval session ended", Action: selected.Action, Target: selected.Target,
					RequestID: selected.ID, AttemptID: selected.Attempt, Fingerprint: fp, ExpiresAt: selected.ExpiresAt}
				return nil
			}
		}
		if selected == nil && call.Facts.OwnerChannel == "external" {
			for _, r := range state.Requests {
				if r.Status != Pending || r.RequestedChannel != "external" || r.ToolName != call.Facts.ToolName ||
					r.Actor != call.Actor || r.HarnessSession != call.Facts.Session || r.Harness != call.Facts.Harness {
					continue
				}
				reason := "another external approval is pending for this tool: " + r.ID
				id, err := newAttemptID()
				if err != nil {
					return err
				}
				a := appendAttempt(state, r, call.ToolCallID, now, gate.Deny, reason, "", id)
				auth = Authorization{Decision: gate.Deny, Reason: reason, Action: call.Match.Action, Target: call.Match.Target,
					RequestID: r.ID, AttemptID: a.ID, Fingerprint: fp, ExpiresAt: r.ExpiresAt}
				return nil
			}
		}
		if selected == nil && (external == nil || call.Facts.OwnerChannel != "external") && !gate.PermissionModeAsks(call.PermissionMode) {
			r := requestFor(call, s.scope, revision, fp, toolDigest)
			id, err := newID()
			if err != nil {
				return err
			}
			r.ID, r.RequestedChannel = id, call.Facts.OwnerChannel
			r.RequestedAt, r.ExpiresAt = now.UTC(), now.Add(time.Duration(policy.ApprovalTTLSeconds)*time.Second).UTC()
			auth, err = denyNoPromptApproval(state, r, call.ToolCallID, now)
			return err
		}
		if selected == nil && !channelAvailable(call.Facts.OwnerChannel) {
			r := requestFor(call, s.scope, revision, fp, toolDigest)
			id, err := newID()
			if err != nil {
				return err
			}
			r.ID, r.Status = id, Denied
			r.RequestedAt, r.ExpiresAt, r.DecidedAt = now.UTC(), now.Add(time.Duration(policy.ApprovalTTLSeconds)*time.Second).UTC(), at(now)
			r.Attempt, err = newAttemptID()
			if err != nil {
				return err
			}
			state.Requests[id] = r
			a := appendAttempt(state, r, call.ToolCallID, now, gate.Deny, "owner channel unavailable", "", r.Attempt)
			auth = Authorization{Decision: gate.Deny, Reason: "owner channel unavailable", Action: r.Action, Target: r.Target,
				RequestID: id, AttemptID: a.ID, Fingerprint: fp, ExpiresAt: r.ExpiresAt}
			return nil
		}
		if selected == nil {
			r := requestFor(call, s.scope, revision, fp, toolDigest)
			id, err := newID()
			if err != nil {
				return err
			}
			r.ID, r.Status = id, Pending
			r.Attempt, err = newAttemptID()
			if err != nil {
				return err
			}
			r.RequestedAt, r.ExpiresAt = now.UTC(), now.Add(time.Duration(policy.ApprovalTTLSeconds)*time.Second).UTC()
			r.RequestedChannel = call.Facts.OwnerChannel
			state.Requests[id] = r
			selected = &r
			appendAttempt(state, r, call.ToolCallID, now, gate.Ask, "", "", r.Attempt)
		}
		r := *selected
		r.Actor, r.BaseRoot, r.QueueSession = call.Actor, s.scope.BaseRoot, s.scope.QueueSession
		r.HarnessSession, r.Harness = call.Facts.Session, call.Facts.Harness
		r.Action, r.Target = call.Match.Action, boundedSummary(call.Match.Target)
		if r.Status == Pending {
			state.Requests[r.ID] = r
			attempt := state.attempt(r.Attempt)
			if attempt == nil {
				return fmt.Errorf("pending request has no audit entry")
			}
			auth = Authorization{Decision: gate.Ask, Reason: "one-way owner approval required", Action: r.Action, Target: r.Target,
				RequestID: r.ID, AttemptID: attempt.ID, Fingerprint: fp, ExpiresAt: r.ExpiresAt}
			return nil
		}
		id, err := newAttemptID()
		if err != nil {
			return err
		}
		r.Attempt, r.ActiveAttempt = id, id
		state.Requests[r.ID] = r
		attempt := appendAttempt(state, r, call.ToolCallID, now, gate.Allow, "", r.EvidenceChannel, id)
		auth = Authorization{Decision: gate.Allow, Reason: "cached owner approval after failed execution", Action: r.Action, Target: r.Target,
			RequestID: r.ID, AttemptID: attempt.ID, Fingerprint: fp, ExpiresAt: r.ExpiresAt}
		return nil
	}); err != nil {
		auth, _ := denied("approval state unavailable")
		return auth, fmt.Errorf("approval state unavailable: %w", err)
	}
	return auth, nil
}

func (s *State) attempt(id string) *Attempt {
	for i := range s.Attempts {
		if s.Attempts[i].ID == id {
			return &s.Attempts[i]
		}
	}
	return nil
}

func appendAttempt(state *State, r Request, toolCallID string, now time.Time, decision, reason, channel, id string) *Attempt {
	expires := r.ExpiresAt
	if now.After(expires) {
		expires = now.UTC()
	}
	if a := state.attempt(id); a != nil {
		a.Decision, a.Reason, a.Channel = decision, reason, channel
		return a
	}
	state.Attempts = append(state.Attempts, Attempt{
		ID: id, Request: r.ID, ToolCall: toolCallID,
		Actor: r.Actor, BaseRoot: r.BaseRoot, QueueSession: r.QueueSession,
		HarnessSession: r.HarnessSession, Harness: r.Harness,
		Action: r.Action, Target: r.Target, Decision: decision, Channel: channel,
		PermissionMode: r.PermissionMode,
		Fingerprint:    r.Fingerprint, ExpiresAt: expires, Started: now.UTC(), Reason: reason,
	})
	return &state.Attempts[len(state.Attempts)-1]
}

const noPromptApprovalReason = "owner prompt is not certain in this permission mode; run it in default, acceptEdits or auto mode"

func denyNoPromptApproval(state *State, r Request, toolCallID string, now time.Time) (Authorization, error) {
	if r.Status == Denied {
		return Authorization{Decision: gate.Deny, Reason: noPromptApprovalReason, Action: r.Action, Target: r.Target,
			RequestID: r.ID, AttemptID: r.Attempt, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt}, nil
	}
	id, err := newAttemptID()
	if err != nil {
		return Authorization{}, err
	}
	r.Status, r.DecidedAt, r.EvidenceChannel = Denied, at(now), ""
	r.ToolCallID, r.Attempt, r.ActiveAttempt = toolCallID, id, ""
	state.Requests[r.ID] = r
	a := appendAttempt(state, r, toolCallID, now, gate.Deny, noPromptApprovalReason, "", id)
	return Authorization{Decision: gate.Deny, Reason: noPromptApprovalReason, Action: r.Action, Target: r.Target,
		RequestID: r.ID, AttemptID: a.ID, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt}, nil
}

func denyOwnerEvidenceMismatch(state *State, r Request, now time.Time) (Authorization, error) {
	id, err := newAttemptID()
	if err != nil {
		return Authorization{}, err
	}
	reason := "owner approval evidence does not match the request"
	r.Status, r.DecidedAt, r.EvidenceChannel = Denied, at(now), ""
	r.Attempt, r.ActiveAttempt = id, ""
	state.Requests[r.ID] = r
	a := appendAttempt(state, r, r.ToolCallID, now, gate.Deny, reason, "", id)
	return Authorization{Decision: gate.Deny, Reason: reason, Action: r.Action, Target: r.Target,
		RequestID: r.ID, AttemptID: a.ID, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt}, nil
}

func refuseUnpublishedApproval(state *State, r Request, call Call, fingerprint string, now time.Time, reason string) (Authorization, error) {
	id, err := newAttemptID()
	if err != nil {
		return Authorization{}, err
	}
	if r.ActiveAttempt != "" {
		if current := state.attempt(r.Attempt); current != nil && current.Outcome == "" {
			current.Outcome, current.Finished, current.Reason = outcomeCanceled, at(now), reason
		}
	}
	r.Status, r.ActiveAttempt = Expired, ""
	state.Requests[r.ID] = r
	a := appendAttempt(state, r, call.ToolCallID, now, gate.Deny, reason, "", id)
	return Authorization{Decision: gate.Deny, Reason: reason, Action: r.Action, Target: r.Target,
		RequestID: r.ID, AttemptID: a.ID, Fingerprint: fingerprint, ExpiresAt: r.ExpiresAt}, nil
}

func refuseApprovalReuse(state *State, r Request, call Call, fingerprint string, now time.Time, reason string) (Authorization, error) {
	id, err := newAttemptID()
	if err != nil {
		return Authorization{}, err
	}
	reason = boundedReason(reason)
	a := appendAttempt(state, r, call.ToolCallID, now, gate.Deny, reason, "", id)
	return Authorization{Decision: gate.Deny, Reason: reason, Action: r.Action, Target: r.Target,
		RequestID: r.ID, AttemptID: a.ID, Fingerprint: fingerprint, ExpiresAt: r.ExpiresAt}, nil
}

// BindDialog attaches an exact receiver request to the pending reservation.
// It supplies no decision and may precede publication. If a request file
// already exists, its identity must match the supplied request.
func (s *Store) BindDialog(requestID, toolCallID, bindingName string, req dialog.Request, input json.RawMessage, now time.Time) error {
	if now.IsZero() || !validID(toolCallID) {
		return fmt.Errorf("invalid dialog binding")
	}
	publishedDigest, err := dialogRequestDigest(req)
	if err != nil {
		return fmt.Errorf("invalid dialog content")
	}
	return s.transaction(now, func(state *State) error {
		r, ok := state.Requests[requestID]
		if !ok || r.ToolCallID != toolCallID || r.Status != Pending {
			return fmt.Errorf("pending approval and tool call do not match")
		}
		if r.HarnessSession != req.Session || r.Harness != req.Harness || req.Tool == "" {
			return fmt.Errorf("dialog session or tool is missing")
		}
		if req.ApprovalRequest != requestID || req.ToolCallID != toolCallID {
			return fmt.Errorf("dialog approval request or tool call does not match")
		}
		toolDigest, err := toolDigestFor(req.Tool, input)
		if err != nil || toolDigest != r.ToolDigest {
			return fmt.Errorf("dialog tool input differs from the classified call")
		}
		if (r.DialogID != "" || r.DialogBinding != "") && (r.DialogID != req.ID || r.DialogBinding != bindingName) {
			return fmt.Errorf("request already has a different dialog")
		}
		if r.DialogDigest != "" && r.DialogDigest != publishedDigest {
			return fmt.Errorf("dialog content differs from the bound request")
		}
		dir, err := dialog.DirRead(bindingName)
		if err != nil {
			return err
		}
		_, stored, _, _, err := dialog.Lookup(dir, req.ID)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err == nil && (stored.ID != req.ID || stored.Harness != req.Harness || stored.Session != req.Session || stored.Tool != req.Tool ||
			stored.ApprovalRequest != requestID || stored.ToolCallID != toolCallID) {
			return fmt.Errorf("dialog does not match the original receiver request")
		}
		r.DialogID, r.DialogBinding, r.DialogDigest = req.ID, bindingName, publishedDigest
		state.Requests[requestID] = r
		return nil
	})
}

// ResolveOwner consumes a trusted receiver's owner decision and, on approval,
// reserves this harness tool call in the same state transaction.
// A timeout, missing answer, wrong channel, or wrong tool call is a denial.
func (s *Store) ResolveOwner(requestID, toolCallID string, now time.Time) (Authorization, error) {
	return s.resolveOwner(requestID, toolCallID, false, now)
}

// ResolveOwnerPrivate requires decisions/ proof on the first resolution.
// Legacy resolved/ proof is never sufficient for a new receiver decision.
func (s *Store) ResolveOwnerPrivate(requestID, toolCallID string, now time.Time) (Authorization, error) {
	return s.resolveOwner(requestID, toolCallID, true, now)
}

func (s *Store) resolveOwner(requestID, toolCallID string, requirePrivate bool, now time.Time) (Authorization, error) {
	if now.IsZero() || !validID(toolCallID) {
		return denied("invalid tool-call metadata")
	}
	var auth Authorization
	if err := s.transaction(now, func(state *State) error {
		r, ok := state.Requests[requestID]
		if !ok || r.ToolCallID != toolCallID || r.Status != Pending && r.Status != Approved && r.Status != Denied {
			return fmt.Errorf("approval and tool call do not match")
		}
		var err error
		auth, err = s.resolveOwnerState(state, r, requirePrivate, now)
		return err
	}); err != nil {
		log.Printf("actiongate: owner resolution failed: %v", err)
		return denied("owner decision could not be verified")
	}
	return auth, nil
}

// resolveOwnerState records a new resolution once. An identical replay of an
// already-applied board decision returns the active reservation without
// adding an execution or an audit entry.
func (s *Store) resolveOwnerState(state *State, r Request, requirePrivate bool, now time.Time) (Authorization, error) {
	if r.RequestedChannel != "external" && !gate.PermissionModeAsks(r.PermissionMode) {
		return denyNoPromptApproval(state, r, r.ToolCallID, now)
	}
	proof, err := readOwnerDecisionMode(r.DialogBinding, r.DialogID, r.ID, r.ToolCallID, r.ToolDigest, r.OwnerKeyDigest, requirePrivate || r.PrivateDecision)
	if err == nil && proof.Channel == "board" {
		proof.OwnerKeyDigest = r.OwnerKeyDigest
		proof.OwnerChannel = r.OwnerChannel
		proof.OwnerProofBy = r.OwnerProofBy
	}
	if err == nil {
		err = validateOwnerDecisionForRequest(proof, r)
	}
	if errors.Is(err, errOwnerEvidenceMismatch) {
		log.Printf("actiongate: owner resolution identity rejected: %v", err)
		if r.Status == Pending {
			return denyOwnerEvidenceMismatch(state, r, now)
		}
		return Authorization{}, err
	}
	if err != nil {
		return Authorization{}, err
	}
	return s.resolveOwnerProof(state, r, proof, now)
}

// resolveOwnerProof applies already validated dialog evidence. The caller
// writes private proof before calling this and publishes visible proof after.
func (s *Store) resolveOwnerProof(state *State, r Request, proof ownerDecision, now time.Time) (Authorization, error) {
	if proof.Approved && r.RequestedChannel == "external" {
		return Authorization{}, fmt.Errorf("external approval requires the signed retry path")
	}
	decision, reason := gate.Deny, "owner denied one-way action"
	if proof.Approved {
		decision, reason = gate.Allow, "owner approved exact action"
	}
	if r.Status == Approved && proof.Approved && r.ActiveAttempt != "" {
		if attempt := state.attempt(r.ActiveAttempt); attempt != nil && attempt.ToolCall == r.ToolCallID {
			return Authorization{Decision: decision, Reason: reason, Action: r.Action, Target: r.Target,
				RequestID: r.ID, AttemptID: r.Attempt, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt}, nil
		}
	}
	if r.Status == Denied && !proof.Approved {
		return Authorization{Decision: decision, Reason: reason, Action: r.Action, Target: r.Target,
			RequestID: r.ID, AttemptID: r.Attempt, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt}, nil
	}
	if r.Status == Approved && !proof.Approved && r.ActiveAttempt == "" {
		id, err := newAttemptID()
		if err != nil {
			return Authorization{}, err
		}
		r.Status, r.DecidedAt, r.EvidenceChannel = Denied, at(proof.At), proof.Channel
		r.Attempt = id
		state.Requests[r.ID] = r
		a := appendAttempt(state, r, r.ToolCallID, now, gate.Deny, reason, proof.Channel, id)
		return Authorization{Decision: gate.Deny, Reason: reason, Action: r.Action, Target: r.Target,
			RequestID: r.ID, AttemptID: a.ID, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt}, nil
	}
	if r.Status != Pending {
		return Authorization{}, fmt.Errorf("approval state conflicts with the dialog resolution")
	}
	r.DecidedAt, r.EvidenceChannel = at(proof.At), proof.Channel
	r.PrivateDecision = proof.Private
	r.OwnerKeyDigest, r.OwnerChannel = proof.OwnerKeyDigest, proof.OwnerChannel
	r.OwnerProofBy = proof.OwnerProofBy
	r.LinkCredentialDigest, r.LinkDocumentDigest = proof.LinkCredentialDigest, proof.LinkDocumentDigest
	r.Status = Denied
	if proof.Approved {
		r.Status, r.ActiveAttempt = Approved, r.Attempt
	}
	state.Requests[r.ID] = r
	auditReason := ""
	if decision == gate.Deny {
		auditReason = reason
	}
	a := appendAttempt(state, r, r.ToolCallID, now, decision, auditReason, proof.Channel, r.Attempt)
	return Authorization{Decision: decision, Reason: reason, Action: r.Action, Target: r.Target,
		RequestID: r.ID, AttemptID: a.ID, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt}, nil
}

// Finish spends an approved active attempt on success. After failure it
// releases only complete directory evidence for retry within its TTL; an
// incomplete-evidence decision is one-time and expires. Identical result
// replay is idempotent; any other mutation of spent state is refused.
func (s *Store) Finish(requestID, toolCallID string, succeeded bool, now time.Time) error {
	if now.IsZero() || !validID(toolCallID) {
		return fmt.Errorf("invalid completion metadata")
	}
	return s.transaction(now, func(state *State) error {
		r, ok := state.Requests[requestID]
		if !ok {
			return fmt.Errorf("approval not found")
		}
		id := r.Attempt
		a := state.attempt(id)
		if a == nil {
			return fmt.Errorf("audit attempt not found")
		}
		if a.ToolCall != toolCallID {
			return fmt.Errorf("completion tool call does not match the current attempt")
		}
		if err := checkAttemptResultTime(state, r, now); err != nil {
			return err
		}
		outcome := "failed"
		if succeeded {
			outcome = "spent"
		}
		if unresolvedExpiredAttempt(state, r) {
			// The old request is already expired and non-reusable. An exact
			// late result settles it without opening another execution.
			if r.EvidenceChannel == "" {
				r.DecidedAt, r.EvidenceChannel = at(now), "terminal"
			}
			a.Outcome, a.Finished, a.Reason = outcome, at(now), ""
			if succeeded {
				r.Status, r.SpentAt = Spent, at(now)
			} else {
				r.Status = r.StatusAt(now)
			}
			state.Requests[r.ID] = r
			return nil
		}
		if r.Status == Spent || a.Outcome != "" {
			if r.Status == Spent && a.Outcome == outcome && r.ActiveAttempt == "" && succeeded {
				return nil
			}
			if (r.Status == Approved || r.Status == Expired) && a.Outcome == outcome && r.ActiveAttempt == "" && !succeeded {
				return nil
			}
			return fmt.Errorf("approval has already recorded a different completion")
		}
		if r.Status != Approved || r.ActiveAttempt != id {
			return fmt.Errorf("approval is not active for this tool call")
		}
		a.Outcome, a.Finished = outcome, at(now)
		r.ActiveAttempt = ""
		if succeeded {
			r.Status, r.SpentAt = Spent, at(now)
		} else if r.DirectoryEvidenceIncomplete {
			r.Status = Expired
		} else {
			r.Status = r.StatusAt(now)
		}
		state.Requests[requestID] = r
		return nil
	})
}

// View returns the TTL-aware status of one request under the root lock. It
// does not create or extend an approval. Expiry is persisted on the next
// mutation so a board read remains a read.
func (s *Store) View(requestID string, now time.Time) (Request, error) {
	var result Request
	if now.IsZero() {
		return result, fmt.Errorf("invalid view time")
	}
	err := s.transaction(now, func(state *State) error {
		r, ok := state.Requests[requestID]
		if !ok {
			return fmt.Errorf("approval not found")
		}
		result = r
		return errReadOnly
	})
	return result, err
}
