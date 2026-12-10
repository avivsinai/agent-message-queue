package actiongate

import (
	"encoding/hex"
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// RecordBoardOwner records a decision from the existing authenticated board
// owner-action handler. verifiedDigest is the digest of that authenticated
// operation, not a token or an owner message. The receipt is a bounded public
// reference to that operation, not a raw credential. This method must not be
// called for an unverified board request or an agent-proclaimed approval.
// It consumes the existing pending dialog and reserves the exact tool call.
func (s *Store) RecordBoardOwner(requestID, toolCallID string, approved bool, receipt, verifiedDigest string, now time.Time) (Authorization, error) {
	if now.IsZero() || !validID(toolCallID) || !validID(receipt) || !digest(verifiedDigest) {
		return denied("invalid board owner evidence")
	}
	var auth Authorization
	err := s.transaction(now, func(state *State) error {
		r, ok := state.Requests[requestID]
		if !ok || r.ToolCallID != toolCallID {
			return fmt.Errorf("board decision does not match the tool call")
		}
		if r.Status != Pending && r.Status != Approved && r.Status != Denied {
			return fmt.Errorf("board decision is not pending")
		}
		if r.DialogBinding == "" || r.DialogID == "" {
			return fmt.Errorf("board decision has no bound dialog")
		}
		dir, err := dialog.DirRead(r.DialogBinding)
		if err != nil {
			return err
		}
		_, request, _, _, err := dialog.Lookup(dir, r.DialogID)
		if err != nil {
			return err
		}
		outcome := dialog.OutcomeDenied
		if approved {
			outcome = dialog.OutcomeAllowed
		}
		option, err := boardOption(request, approved)
		if err != nil {
			return err
		}
		proof := boardProofDigest(r.DialogBinding, r.DialogID, r.ID, toolCallID, outcome, receipt, verifiedDigest)
		if err := recordBoardEvidence(dir, r.DialogBinding, r.DialogID, r.ID, toolCallID, option, outcome, proof, receipt, verifiedDigest, now.UTC()); err != nil {
			return err
		}
		auth, err = s.resolveOwnerState(state, r, now)
		return err
	})
	if err != nil {
		return denied("board owner decision could not be recorded: " + err.Error())
	}
	return auth, nil
}

func boardOption(request dialog.Request, approved bool) (dialog.Option, error) {
	var selected dialog.Option
	for _, option := range request.Options {
		if option.Scope != dialog.ScopeOnce || option.Deny == approved {
			continue
		}
		if selected.N != 0 {
			return dialog.Option{}, fmt.Errorf("board dialog has ambiguous once options")
		}
		selected = option
	}
	if selected.N == 0 {
		return dialog.Option{}, fmt.Errorf("board dialog has no once decision")
	}
	return selected, nil
}

func boardProofDigest(binding, dialogID, requestID, toolCallID, outcome, receipt, verifiedDigest string) string {
	return hex.EncodeToString(sum([]byte("actiongate/board-owner-v1\x00" + binding + "\x00" + dialogID + "\x00" + requestID + "\x00" + toolCallID + "\x00" + outcome + "\x00" + receipt + "\x00" + verifiedDigest)))
}

func recordBoardEvidence(dir, binding, dialogID, requestID, toolCallID string, option dialog.Option, outcome, proof, receipt, verifiedDigest string, at time.Time) error {
	_, request, answer, resolved, err := dialog.Lookup(dir, dialogID)
	if err != nil {
		return err
	}
	if resolved != nil {
		if err := validateBoardEvidence(binding, dialogID, requestID, toolCallID, request, answer, resolved); err != nil {
			return err
		}
		if resolved.Outcome != outcome || answer.DocumentDigest != proof {
			return fmt.Errorf("dialog already has a different board decision")
		}
		return nil
	}
	{
		if answer != nil {
			if answer.By != dialog.ByBoard || answer.DocumentDigest != proof {
				return fmt.Errorf("dialog already has an answer")
			}
		} else {
			if _, err := dialog.BindEvent(dir, verifiedDigest, dialogID); err != nil {
				return err
			}
			wrote, err := dialog.WriteAnswer(dir, dialog.Answer{ID: dialogID, Option: option.N, By: dialog.ByBoard, At: at,
				DocumentDigest: proof, Credential: receipt, Event: verifiedDigest})
			if err != nil {
				return err
			}
			if !wrote {
				return fmt.Errorf("dialog already has an answer")
			}
		}
		if _, err := dialog.BindEvent(dir, verifiedDigest, dialogID); err != nil {
			return err
		}
		wrote, err := dialog.Resolve(dir, dialog.Resolved{ID: dialogID, Outcome: outcome, Label: option.Label, By: dialog.ByBoard, At: at})
		if err != nil {
			return err
		}
		if !wrote {
			return fmt.Errorf("dialog was resolved concurrently")
		}
	}
	return nil
}

func validateBoardEvidence(binding, dialogID, requestID, toolCallID string, request dialog.Request, answer *dialog.Answer, resolved *dialog.Resolved) error {
	if answer == nil || resolved == nil || answer.ID != dialogID || resolved.ID != dialogID ||
		answer.By != dialog.ByBoard || resolved.By != dialog.ByBoard ||
		resolved.Outcome != dialog.OutcomeAllowed && resolved.Outcome != dialog.OutcomeDenied ||
		!validID(answer.Credential) || !digest(answer.Event) {
		return fmt.Errorf("board owner evidence is incomplete")
	}
	option, err := boardOption(request, resolved.Outcome == dialog.OutcomeAllowed)
	if err != nil || answer.Option != option.N {
		return fmt.Errorf("board owner evidence is not a once-scoped choice")
	}
	want := boardProofDigest(binding, dialogID, requestID, toolCallID, resolved.Outcome, answer.Credential, answer.Event)
	if answer.DocumentDigest != want {
		return fmt.Errorf("board owner evidence does not match the request")
	}
	return nil
}
