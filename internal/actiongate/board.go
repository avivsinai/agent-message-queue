package actiongate

import (
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// ErrBoardDecisionConflict identifies a different validated board decision.
// It does not classify I/O failures or uncertain writes.
var ErrBoardDecisionConflict = errors.New("board decision conflicts with existing evidence")

// ErrBoardDenialConflict identifies a conflict with complete existing board
// denial evidence. It also matches ErrBoardDecisionConflict.
var ErrBoardDenialConflict = fmt.Errorf("%w: existing board denial", ErrBoardDecisionConflict)

// BoardSignoff is opaque proof returned only by a successful passkey assertion.
type BoardSignoff = passkey.BoardSignoff

// RecordBoardApproval records one verified board approval. The signed action
// digest and request tool digest remain separate bindings throughout replay.
func (s *Store) RecordBoardApproval(requestID, toolCallID string, proof BoardSignoff, now time.Time, authorize ...func() (time.Time, error)) (Authorization, error) {
	receipt, signedDigest, toolDigest, credentialID, ownerKeyDigest := proof.Values()
	boundRequest, boundCall := proof.Request()
	if boundRequest != requestID || boundCall != toolCallID {
		return denied("board signoff approves a different request")
	}
	if now.IsZero() || !validID(toolCallID) || !validID(receipt) || !validID(credentialID) ||
		!digest(signedDigest) || !digest(toolDigest) || !digest(ownerKeyDigest) {
		return denied("invalid board owner evidence")
	}
	var auth Authorization
	err := s.transaction(now, func(state *State) error {
		r, ok := state.Requests[requestID]
		if !ok || r.ToolCallID != toolCallID || toolDigest != r.ToolDigest {
			return fmt.Errorf("board decision does not match the authenticated tool")
		}
		if r.RequestedChannel == "external" {
			return fmt.Errorf("external approval requires the signed retry path")
		}
		if r.Status != Pending && (r.Status != Approved || r.EvidenceChannel != "board") {
			return fmt.Errorf("%w: board decision is not pending", ErrBoardDecisionConflict)
		}
		if r.DialogBinding == "" || r.DialogID == "" {
			return fmt.Errorf("board decision has no bound dialog")
		}
		dir, err := dialog.DirRead(r.DialogBinding)
		if err != nil {
			return err
		}
		_, request, answer, visible, err := dialog.Lookup(dir, r.DialogID)
		if err != nil {
			return err
		}
		if err := validateOwnerDialogForRequest(request, r); err != nil {
			return err
		}
		option, err := boardApprovalOption(request)
		if err != nil {
			return err
		}
		documentDigest := boardApprovalProofDigest(r.DialogBinding, r.DialogID, r.ID, toolCallID, receipt, toolDigest, ownerKeyDigest)
		if r.Status == Approved {
			if r.OwnerKeyDigest != ownerKeyDigest || r.OwnerChannel != "board" || r.OwnerProofBy != dialog.ByBoard || !r.PrivateDecision {
				return fmt.Errorf("%w: board approval identity changed", ErrBoardDecisionConflict)
			}
			if answer != nil && validateExistingBoardAnswerOutcome(r.DialogBinding, r.DialogID, r.ID, toolCallID, request, answer, option, dialog.OutcomeAllowed, documentDigest, receipt, signedDigest, toolDigest, ownerKeyDigest) == nil {
				private, found, readErr := dialog.ReadOwnerDecision(dir, r.DialogID)
				if readErr != nil || !found || visible == nil || private.Outcome != dialog.OutcomeAllowed || visible.Outcome != dialog.OutcomeAllowed ||
					validateBoardEvidenceDigest(r.DialogBinding, r.DialogID, r.ID, toolCallID, request, answer, &private, toolDigest, ownerKeyDigest) != nil ||
					validateBoardEvidenceDigest(r.DialogBinding, r.DialogID, r.ID, toolCallID, request, answer, visible, toolDigest, ownerKeyDigest) != nil {
					return fmt.Errorf("%w: board approval evidence is incomplete or corrupt", ErrBoardDecisionConflict)
				}
				if r.ActiveAttempt != r.Attempt {
					return fmt.Errorf("%w: board approval has no original reservation", ErrBoardDecisionConflict)
				}
				auth = Authorization{Decision: gate.Allow, Reason: "owner approved exact action", Action: r.Action, Target: r.Target,
					RequestID: r.ID, AttemptID: r.Attempt, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt, Replayed: true}
				return errReadOnly
			}
			return fmt.Errorf("%w: approved request has no exact board replay", ErrBoardDecisionConflict)
		}
		if !gate.PermissionModeAsks(r.PermissionMode) {
			var err error
			auth, err = denyNoPromptApproval(state, r, toolCallID, now)
			return err
		}
		if err := recordBoardEvidence(dir, r.DialogBinding, r.DialogID, r.ID, toolCallID, request, option, dialog.OutcomeAllowed, documentDigest, receipt, signedDigest, toolDigest, ownerKeyDigest, now.UTC()); err != nil {
			return err
		}
		_, _, recordedAnswer, _, err := dialog.Lookup(dir, r.DialogID)
		if err != nil || recordedAnswer == nil || recordedAnswer.At.IsZero() {
			return fmt.Errorf("board approval answer is missing after private proof")
		}
		ownerProof := ownerDecision{Approved: true, Channel: "board", At: recordedAnswer.At.UTC(), Dialog: request,
			OwnerKeyDigest: ownerKeyDigest, OwnerChannel: "board", OwnerProofBy: dialog.ByBoard,
			DecisionLabel: option.Label, Private: true}
		auth, err = s.resolveOwnerProof(state, r, ownerProof, now)
		if err != nil {
			return err
		}
		if err := publishBoardEvidence(dir, r.DialogBinding, r.DialogID, r.ID, toolCallID, request, dialog.OutcomeAllowed, documentDigest, toolDigest, ownerKeyDigest); err != nil {
			return errors.Join(errRollback, err)
		}
		return nil
	}, func() (time.Time, error) {
		if len(authorize) > 0 && authorize[0] != nil {
			fresh, err := authorize[0]()
			if err != nil {
				return time.Time{}, err
			}
			now = fresh
		}
		return now, nil
	})
	if err != nil {
		reason := "board owner decision could not be recorded: " + err.Error()
		return Authorization{Decision: gate.Deny, Reason: reason}, fmt.Errorf("board owner decision could not be recorded: %w", err)
	}
	return auth, nil
}

func boardApprovalOption(request dialog.Request) (dialog.Option, error) {
	var selected dialog.Option
	for _, option := range request.Options {
		if option.Scope != dialog.ScopeOnce || option.Deny || option.Value != "allow" {
			continue
		}
		if selected.N != 0 {
			return dialog.Option{}, fmt.Errorf("board dialog has ambiguous once approval options")
		}
		selected = option
	}
	if selected.N == 0 {
		return dialog.Option{}, fmt.Errorf("board dialog has no once approval option")
	}
	return selected, nil
}

// RecordBoardDenial records a denial from the authenticated board owner-action
// handler. verifiedDigest is the digest of that authenticated operation, not a
// token or owner message. The receipt is a bounded public reference to that
// operation. Board approval is deliberately unsupported.
func (s *Store) RecordBoardDenial(requestID, toolCallID, receipt, verifiedDigest string, now time.Time) (Authorization, error) {
	if now.IsZero() || !validID(toolCallID) || !validID(receipt) || !digest(verifiedDigest) {
		return denied("invalid board owner evidence")
	}
	var auth Authorization
	err := s.transaction(now, func(state *State) error {
		r, ok := state.Requests[requestID]
		if !ok || r.ToolCallID != toolCallID {
			return fmt.Errorf("board decision does not match the tool call")
		}
		if verifiedDigest != r.ToolDigest {
			return fmt.Errorf("board decision does not match the authenticated tool digest")
		}
		if r.Status != Pending && (r.Status != Denied || r.EvidenceChannel != "board" && r.RequestedChannel != "external") {
			return fmt.Errorf("%w: board decision is not pending", ErrBoardDecisionConflict)
		}
		if r.DialogBinding == "" || r.DialogID == "" {
			return fmt.Errorf("board decision has no bound dialog")
		}
		dir, err := dialog.DirRead(r.DialogBinding)
		if err != nil {
			return err
		}
		_, request, answer, _, err := dialog.Lookup(dir, r.DialogID)
		if err != nil {
			return err
		}
		if err := validateOwnerDialogForRequest(request, r); err != nil {
			return err
		}
		option, err := boardDenialOption(request)
		if err != nil {
			return err
		}
		proof := boardProofDigest(r.DialogBinding, r.DialogID, r.ID, toolCallID, dialog.OutcomeDenied, receipt, verifiedDigest)
		if r.Status == Denied {
			if answer != nil && validateExistingBoardAnswer(r.DialogBinding, r.DialogID, r.ID, toolCallID, request, answer, option, proof, receipt, verifiedDigest) == nil {
				reason := "owner denied one-way action"
				if r.RequestedChannel == "external" {
					reason = "owner denied external action"
				}
				auth = Authorization{Decision: gate.Deny, Reason: reason, Action: r.Action, Target: r.Target,
					RequestID: r.ID, AttemptID: r.Attempt, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt}
				return errReadOnly
			}
			if answer != nil && answer.Credential != receipt && answer.Event == verifiedDigest &&
				verifiedExistingBoardDenial(r.DialogBinding, r.DialogID, r.ID, toolCallID, request, answer, option) {
				return ErrBoardDenialConflict
			}
			return fmt.Errorf("%w: denied request has no exact board replay", ErrBoardDecisionConflict)
		}
		// Only a pending request may create board evidence.
		if err := recordBoardEvidence(dir, r.DialogBinding, r.DialogID, r.ID, toolCallID, request, option, dialog.OutcomeDenied, proof, receipt, verifiedDigest, verifiedDigest, "", now.UTC()); err != nil {
			return err
		}
		if r.RequestedChannel == "external" {
			// External denial remains pending until the exact retry consumes the
			// once-denied answer. It never supplies external approval evidence.
			if err := publishBoardEvidence(dir, r.DialogBinding, r.DialogID, r.ID, toolCallID, request, dialog.OutcomeDenied, proof, verifiedDigest, ""); err != nil {
				return err
			}
			auth = Authorization{Decision: gate.Deny, Reason: "owner denied external action", Action: r.Action, Target: r.Target,
				RequestID: r.ID, AttemptID: r.Attempt, Fingerprint: r.Fingerprint, ExpiresAt: r.ExpiresAt}
			return nil
		}
		auth, err = s.resolveOwnerState(state, r, true, now)
		if err != nil {
			return err
		}
		return publishBoardEvidence(dir, r.DialogBinding, r.DialogID, r.ID, toolCallID, request, dialog.OutcomeDenied, proof, verifiedDigest, "")
	})
	if err != nil {
		reason := "board owner decision could not be recorded: " + err.Error()
		return Authorization{Decision: gate.Deny, Reason: reason}, fmt.Errorf("board owner decision could not be recorded: %w", err)
	}
	return auth, nil
}

func boardDenialOption(request dialog.Request) (dialog.Option, error) {
	var selected dialog.Option
	for _, option := range request.Options {
		if option.Scope != dialog.ScopeOnce || !option.Deny {
			continue
		}
		if selected.N != 0 {
			return dialog.Option{}, fmt.Errorf("board dialog has ambiguous once denial options")
		}
		selected = option
	}
	if selected.N == 0 {
		return dialog.Option{}, fmt.Errorf("board dialog has no once denial option")
	}
	return selected, nil
}

func boardProofDigest(binding, dialogID, requestID, toolCallID, outcome, receipt, verifiedDigest string) string {
	return boardProofDigestWithOwner(binding, dialogID, requestID, toolCallID, outcome, receipt, verifiedDigest, "")
}

func boardApprovalProofDigest(binding, dialogID, requestID, toolCallID, receipt, toolDigest, ownerKeyDigest string) string {
	return boardProofDigestWithOwner(binding, dialogID, requestID, toolCallID, dialog.OutcomeAllowed, receipt, toolDigest, ownerKeyDigest)
}

func boardProofDigestWithOwner(binding, dialogID, requestID, toolCallID, outcome, receipt, verifiedDigest, ownerKeyDigest string) string {
	document := "actiongate/board-owner-v1\x00" + binding + "\x00" + dialogID + "\x00" + requestID + "\x00" + toolCallID + "\x00" + outcome + "\x00" + receipt + "\x00" + verifiedDigest
	if ownerKeyDigest != "" {
		document += "\x00" + ownerKeyDigest
	}
	return hex.EncodeToString(sum([]byte(document)))
}

func recordBoardEvidence(dir, binding, dialogID, requestID, toolCallID string, request dialog.Request, option dialog.Option, outcome, proof, receipt, signedDigest, toolDigest, ownerKeyDigest string, at time.Time) error {
	_, _, answer, visible, err := dialog.Lookup(dir, dialogID)
	if err != nil {
		return err
	}
	if answer != nil {
		if err := validateExistingBoardAnswerOutcome(binding, dialogID, requestID, toolCallID, request, answer, option, outcome, proof, receipt, signedDigest, toolDigest, ownerKeyDigest); err != nil {
			if outcome == dialog.OutcomeDenied && verifiedExistingBoardDenial(binding, dialogID, requestID, toolCallID, request, answer, option) {
				return ErrBoardDenialConflict
			}
			return err
		}
	}
	if visible != nil {
		if err := validateBoardEvidenceDigest(binding, dialogID, requestID, toolCallID, request, answer, visible, toolDigest, ownerKeyDigest); err != nil {
			return err
		}
		if visible.Outcome != outcome || answer.DocumentDigest != proof {
			return fmt.Errorf("%w: dialog already has a different board decision", ErrBoardDecisionConflict)
		}
	}
	private, found, err := dialog.ReadOwnerDecision(dir, dialogID)
	if err != nil {
		return err
	}
	if found {
		if err := validateBoardEvidenceDigest(binding, dialogID, requestID, toolCallID, request, answer, &private, toolDigest, ownerKeyDigest); err != nil {
			return err
		}
		if private.Outcome != outcome || answer.DocumentDigest != proof {
			return fmt.Errorf("%w: private dialog already has a different board decision", ErrBoardDecisionConflict)
		}
	}
	if answer == nil {
		if visible != nil || found {
			return fmt.Errorf("board owner evidence has no answer")
		}
		boundDialog, err := dialog.BindEvent(dir, signedDigest, dialogID)
		if err != nil {
			return err
		}
		if outcome == dialog.OutcomeAllowed && boundDialog != dialogID {
			return fmt.Errorf("signed event is bound to another dialog")
		}
		wrote, err := dialog.WriteAnswer(dir, dialog.Answer{ID: dialogID, Option: option.N, By: dialog.ByBoard, At: at,
			DocumentDigest: proof, Credential: receipt, Event: signedDigest})
		if err != nil {
			return err
		}
		if !wrote {
			return fmt.Errorf("dialog already has an answer")
		}
		answer = &dialog.Answer{ID: dialogID, Option: option.N, By: dialog.ByBoard, At: at,
			DocumentDigest: proof, Credential: receipt, Event: signedDigest}
	}
	boundDialog, err := dialog.BindEvent(dir, answer.Event, dialogID)
	if err != nil {
		return err
	}
	if outcome == dialog.OutcomeAllowed && boundDialog != dialogID {
		return fmt.Errorf("signed event is bound to another dialog")
	}
	if !found {
		when := at
		if !answer.At.IsZero() {
			when = answer.At
		}
		private = dialog.Resolved{ID: dialogID, Outcome: outcome, Label: option.Label, By: dialog.ByBoard, At: when.UTC()}
		won, err := dialog.RecordOwnerDecision(dir, private)
		if err != nil {
			return err
		}
		if !won {
			stored, ok, err := dialog.ReadOwnerDecision(dir, dialogID)
			if err != nil || !ok {
				return fmt.Errorf("private board decision could not be read after a concurrent write")
			}
			if err := validateBoardEvidenceDigest(binding, dialogID, requestID, toolCallID, request, answer, &stored, toolDigest, ownerKeyDigest); err != nil {
				return err
			}
			if stored.Outcome != outcome || answer.DocumentDigest != proof {
				return fmt.Errorf("%w: private dialog already has a different board decision", ErrBoardDecisionConflict)
			}
		}
	}
	return nil
}

func publishBoardEvidence(dir, binding, dialogID, requestID, toolCallID string, request dialog.Request, outcome, proof, toolDigest, ownerKeyDigest string) error {
	_, _, answer, visible, err := dialog.Lookup(dir, dialogID)
	if err != nil {
		return err
	}
	if visible != nil {
		if err := validateBoardEvidenceDigest(binding, dialogID, requestID, toolCallID, request, answer, visible, toolDigest, ownerKeyDigest); err != nil {
			return err
		}
		if visible.Outcome != outcome || answer.DocumentDigest != proof {
			return fmt.Errorf("%w: dialog already has a different board decision", ErrBoardDecisionConflict)
		}
		return nil
	}
	private, found, err := dialog.ReadOwnerDecision(dir, dialogID)
	if err != nil || !found {
		return fmt.Errorf("private board decision is missing")
	}
	if err := validateBoardEvidenceDigest(binding, dialogID, requestID, toolCallID, request, answer, &private, toolDigest, ownerKeyDigest); err != nil {
		return err
	}
	if private.Outcome != outcome || answer.DocumentDigest != proof {
		return fmt.Errorf("%w: private dialog already has a different board decision", ErrBoardDecisionConflict)
	}
	won, err := dialog.Resolve(dir, private)
	if err != nil {
		return err
	}
	if !won {
		return fmt.Errorf("dialog was resolved concurrently")
	}
	return nil
}

func verifiedExistingBoardDenial(binding, dialogID, requestID, toolCallID string, request dialog.Request, answer *dialog.Answer, option dialog.Option) bool {
	if answer == nil || !validID(answer.Credential) || !digest(answer.Event) {
		return false
	}
	proof := boardProofDigest(binding, dialogID, requestID, toolCallID, dialog.OutcomeDenied, answer.Credential, answer.Event)
	return validateExistingBoardAnswer(binding, dialogID, requestID, toolCallID, request, answer, option, proof, answer.Credential, answer.Event) == nil
}

func validateExistingBoardAnswer(binding, dialogID, requestID, toolCallID string, request dialog.Request, answer *dialog.Answer, option dialog.Option, proof, receipt, verifiedDigest string) error {
	return validateExistingBoardAnswerOutcome(binding, dialogID, requestID, toolCallID, request, answer, option, dialog.OutcomeDenied, proof, receipt, verifiedDigest, verifiedDigest, "")
}

func validateExistingBoardAnswerOutcome(binding, dialogID, requestID, toolCallID string, request dialog.Request, answer *dialog.Answer, option dialog.Option, outcome, proof, receipt, signedDigest, toolDigest, ownerKeyDigest string) error {
	kind := "board approval"
	if outcome == dialog.OutcomeDenied {
		kind = "board denial"
	}
	if answer.ID != dialogID || answer.By != dialog.ByBoard || answer.Option != option.N || answer.DocumentDigest != proof ||
		answer.Credential != receipt || answer.Event != signedDigest {
		return fmt.Errorf("%w: existing answer does not match the %s", ErrBoardDecisionConflict, kind)
	}
	candidate := dialog.Resolved{ID: dialogID, Outcome: outcome, Label: option.Label, By: dialog.ByBoard, At: answer.At}
	if err := validateBoardEvidenceDigest(binding, dialogID, requestID, toolCallID, request, answer, &candidate, toolDigest, ownerKeyDigest); err != nil {
		return fmt.Errorf("%w: existing answer is not exact %s evidence", ErrBoardDecisionConflict, kind)
	}
	if answer.At.IsZero() || answer.Text != "" || len(answer.SignedEvent) != 0 || !answer.ReceivedAt.IsZero() ||
		answer.Agent != "" || answer.Channel != "" || answer.PostEvent != "" {
		return fmt.Errorf("%w: existing answer has non-board metadata", ErrBoardDecisionConflict)
	}
	return nil
}

func validateBoardEvidence(binding, dialogID, requestID, toolCallID string, request dialog.Request, answer *dialog.Answer, resolved *dialog.Resolved) error {
	if answer == nil {
		return fmt.Errorf("board owner evidence is incomplete")
	}
	return validateBoardEvidenceDigest(binding, dialogID, requestID, toolCallID, request, answer, resolved, answer.Event, "")
}

func validateBoardEvidenceDigest(binding, dialogID, requestID, toolCallID string, request dialog.Request, answer *dialog.Answer, resolved *dialog.Resolved, toolDigest, ownerKeyDigest string) error {
	if answer == nil || resolved == nil || answer.ID != dialogID || resolved.ID != dialogID ||
		answer.By != dialog.ByBoard || resolved.By != dialog.ByBoard ||
		(resolved.Outcome != dialog.OutcomeDenied && resolved.Outcome != dialog.OutcomeAllowed) ||
		!validID(answer.Credential) || !digest(answer.Event) || !digest(toolDigest) {
		return fmt.Errorf("board owner evidence is incomplete")
	}
	option, err := boardDenialOption(request)
	if resolved.Outcome == dialog.OutcomeAllowed {
		option, err = boardApprovalOption(request)
	}
	if err != nil || answer.Option != option.N || resolved.Label != option.Label {
		if resolved.Outcome == dialog.OutcomeDenied {
			return fmt.Errorf("board owner evidence is not a once-scoped denial")
		}
		return fmt.Errorf("board owner evidence is not a once-scoped approval")
	}
	want := boardProofDigest(binding, dialogID, requestID, toolCallID, resolved.Outcome, answer.Credential, toolDigest)
	if resolved.Outcome == dialog.OutcomeAllowed {
		if !digest(ownerKeyDigest) {
			return fmt.Errorf("board approval has no registered owner key")
		}
		want = boardApprovalProofDigest(binding, dialogID, requestID, toolCallID, answer.Credential, toolDigest, ownerKeyDigest)
	}
	if answer.DocumentDigest != want {
		return fmt.Errorf("board owner evidence does not match the request")
	}
	return nil
}
