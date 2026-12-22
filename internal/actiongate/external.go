package actiongate

import (
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzevent"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// ExternalApprovalVerifier checks the enrolled pairing behind an already
// signature-verified owner event. Implementations must reject a body-signed
// event, a different owner, and an expired pairing at any supplied time.
type ExternalApprovalVerifier func(request Request, dialogRequest dialog.Request, event buzzevent.Event, receivedAt, now time.Time) error

// refuseExternal records why a matched external retry did not execute. Proof
// failures do not resolve the request or consume an execution reservation.
func (s *Store) refuseExternal(call Call, now time.Time, cause string) (Authorization, error) {
	revision, fp, _, err := fingerprintParts(call.Policy, call.Actor, s.scope, call.Facts)
	if err != nil {
		return Authorization{}, err
	}
	var auth Authorization
	err = s.transaction(now, func(state *State) error {
		for _, r := range state.Requests {
			if r.PolicyRevision != revision || r.Fingerprint != fp || r.RequestedChannel != "external" ||
				(r.Status != Pending && r.Status != Approved) || r.Actor != call.Actor ||
				r.HarnessSession != call.Facts.Session || r.Harness != call.Facts.Harness {
				continue
			}
			reason := boundedReason("external approval refused: " + cause)
			id, err := newAttemptID()
			if err != nil {
				return err
			}
			a := appendAttempt(state, r, call.ToolCallID, now, gate.Deny, reason, "", id)
			auth = Authorization{Decision: gate.Deny, Reason: reason, Action: r.Action, Target: r.Target,
				RequestID: r.ID, Fingerprint: fp, ExpiresAt: r.ExpiresAt, AttemptID: a.ID}
			return nil
		}
		return fmt.Errorf("external refusal has no matching pending request")
	})
	return auth, err
}

// reconcileExternal returns a terminal denial when an owner denied. A valid
// approval changes Pending to idle Approved; the caller's normal Prepare path
// reserves the new tool-call ID in the same transaction.
func externalBinding(name string) (binding.Binding, error) {
	bound, err := binding.ReadNamed(name)
	if err == nil {
		return bound, nil
	}
	tombstones, tombErr := binding.Tombstones()
	if tombErr == nil {
		for _, tomb := range tombstones {
			if tomb.Name == name && tomb.Removed != "" {
				return tomb, nil
			}
		}
	}
	return binding.Binding{}, err
}

func externalSessionEnded(r Request) (bool, error) {
	bound, err := externalBinding(r.DialogBinding)
	if err != nil {
		return false, err
	}
	stateEnded, _ := bound.Liveness()
	return bound.Removed != "" || stateEnded == binding.Ended ||
		bound.RecordedSession() != "" && bound.RecordedSession() != r.HarnessSession, nil
}

func (s *Store) reconcileExternal(state *State, call Call, fingerprint string, now time.Time, verify ExternalApprovalVerifier) (*Authorization, error) {
	var selected Request
	found := false
	for _, r := range state.Requests {
		if r.Fingerprint != fingerprint || (r.Status != Pending && r.Status != Approved) || r.RequestedChannel != "external" {
			continue
		}
		if found {
			return nil, fmt.Errorf("multiple external requests match one fingerprint")
		}
		selected, found = r, true
	}
	if !found {
		return nil, nil
	}
	r := selected
	for _, attempt := range state.Attempts {
		if attempt.Request == r.ID && attempt.Outcome == "spent" {
			return nil, fmt.Errorf("external approval is already spent")
		}
	}
	if r.Actor != call.Actor || r.HarnessSession != call.Facts.Session || r.Harness != call.Facts.Harness ||
		r.ToolName != call.Facts.ToolName || r.PermissionMode != call.PermissionMode {
		return nil, fmt.Errorf("external approval identity changed")
	}
	if r.DialogBinding == "" || r.DialogID == "" {
		if r.Status == Approved {
			return nil, fmt.Errorf("external approved request has no bound dialog")
		}
		return nil, nil
	}
	ended, err := externalSessionEnded(r)
	if err != nil {
		return nil, fmt.Errorf("external approval binding: %w", err)
	}
	if ended {
		if err := expireAtDeadline(state, r, now); err != nil {
			return nil, err
		}
		return &Authorization{Decision: gate.Deny, Reason: "external approval session ended", Action: r.Action, Target: r.Target,
			RequestID: r.ID, AttemptID: r.Attempt, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt}, nil
	}
	dir, err := dialog.DirRead(r.DialogBinding)
	if err != nil {
		return nil, err
	}
	_, req, answer, resolved, err := dialog.Lookup(dir, r.DialogID)
	if err != nil {
		return nil, fmt.Errorf("external dialog proof is unavailable")
	}
	if req.ApprovalRequest != r.ID || !req.ExpiresAt.Equal(r.ExpiresAt) {
		return nil, fmt.Errorf("external dialog does not match its request")
	}
	if answer == nil {
		if r.Status == Approved || resolved != nil {
			return nil, fmt.Errorf("external approved request has no signed owner answer")
		}
		return nil, nil
	}
	if r.ToolCallID == call.ToolCallID {
		return nil, fmt.Errorf("external approval requires a new tool-call ID")
	}
	if option, ok := dialog.ExternalDeny(req, *answer); ok {
		by := answer.By
		if by != dialog.ByBuzz && by != dialog.ByBoard {
			return nil, fmt.Errorf("external denial channel is invalid")
		}
		when := answer.At
		if when.IsZero() {
			when = now
		}
		if resolved == nil {
			won, err := dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeDenied, Label: option.Label, By: by, At: when.UTC()})
			if err != nil || !won {
				return nil, fmt.Errorf("external denial did not win dialog resolution")
			}
		} else if resolved.Outcome != dialog.OutcomeDenied || resolved.Label != option.Label {
			return nil, fmt.Errorf("external denial conflicts with dialog resolution")
		}
		r.Status, r.DecidedAt = Denied, at(when)
		state.Requests[r.ID] = r
		appendAttempt(state, r, r.ToolCallID, now, gate.Deny, "owner denied external action", "", r.Attempt)
		return &Authorization{Decision: gate.Deny, Reason: "owner denied one-way action", Action: r.Action, Target: r.Target,
			RequestID: r.ID, AttemptID: r.Attempt, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt}, nil
	}
	evt, option, err := dialog.VerifyExternalProof(dir, req, *answer, resolved, now)
	if err != nil {
		return nil, err
	}
	if err := verify(r, req, evt, answer.ReceivedAt, now); err != nil {
		return nil, fmt.Errorf("external pairing: %w", err)
	}
	if resolved == nil {
		won, err := dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeAllowed, Label: option.Label, By: dialog.ByBuzz, At: answer.ReceivedAt.UTC()})
		if err != nil {
			return nil, err
		}
		if !won {
			_, req, answer, resolved, err = dialog.Lookup(dir, r.DialogID)
			if err != nil {
				return nil, fmt.Errorf("external dialog proof is unavailable")
			}
			if _, _, err := dialog.VerifyExternalProof(dir, req, *answer, resolved, now); err != nil {
				return nil, err
			}
		}
	}
	if r.Status == Pending {
		r.Status, r.DecidedAt, r.EvidenceChannel = Approved, at(answer.ReceivedAt), "buzz"
		r.ActiveAttempt = ""
	} else if r.EvidenceChannel != "buzz" {
		return nil, fmt.Errorf("external approved request has no signed Buzz evidence")
	}
	state.Requests[r.ID] = r
	return nil, nil
}
