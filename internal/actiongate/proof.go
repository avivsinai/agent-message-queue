package actiongate

import (
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// ownerDecision is read from the receiver's first-writer-wins dialog evidence,
// never from a handle or free text supplied by an agent. The dialog package
// owns the request, answer, and resolution files and their exclusive writes.
type ownerDecision struct {
	Approved bool
	Channel  string
	At       time.Time
}

func readOwnerDecision(bindingName, dialogID, requestID, toolCallID string) (ownerDecision, error) {
	dir, err := dialog.DirRead(bindingName)
	if err != nil {
		return ownerDecision{}, err
	}
	_, request, answer, resolved, err := dialog.Lookup(dir, dialogID)
	if err != nil {
		return ownerDecision{}, err
	}
	if resolved == nil || resolved.ID != dialogID || resolved.At.IsZero() {
		return ownerDecision{}, fmt.Errorf("owner decision is not resolved")
	}
	if answer != nil && answer.ID != dialogID {
		return ownerDecision{}, fmt.Errorf("owner answer differs from the dialog")
	}
	var approved bool
	switch resolved.Outcome {
	case dialog.OutcomeAllowed:
		approved = true
	case dialog.OutcomeDenied:
		approved = false
	default:
		return ownerDecision{}, fmt.Errorf("dialog result is not an owner approval choice")
	}
	proof := ownerDecision{Approved: approved, At: resolved.At}
	switch resolved.By {
	case dialog.ByBuzz:
		// Owner is installed only after an authenticated owner command in this
		// binding. A bare Buzz-looking sender name is not sufficient.
		owner, err := dialog.ReadOwner(bindingName)
		if err != nil {
			return ownerDecision{}, fmt.Errorf("verified owner record: %w", err)
		}
		if owner.PubKey == "" || owner.Channel == "" {
			return ownerDecision{}, fmt.Errorf("verified owner record is incomplete")
		}
		proof.Channel = "buzz"
	case dialog.ByBoard:
		if err := validateBoardEvidence(bindingName, dialogID, requestID, toolCallID, request, answer, resolved); err != nil {
			return ownerDecision{}, err
		}
		proof.Channel = "board"
	case dialog.ByLink:
		owner, err := dialog.ReadOwner(bindingName)
		if err != nil {
			return ownerDecision{}, fmt.Errorf("verified linked-owner record: %w", err)
		}
		if owner.PubKey == "" || owner.Channel == "" {
			return ownerDecision{}, fmt.Errorf("verified linked-owner record is incomplete")
		}
		if answer == nil || answer.By != dialog.ByLink || answer.Credential == "" || answer.DocumentDigest == "" || answer.ID != dialogID {
			return ownerDecision{}, fmt.Errorf("linked-owner evidence is incomplete")
		}
		proof.Channel = "buzz"
	default:
		return ownerDecision{}, fmt.Errorf("owner channel is not permitted")
	}
	if proof.Approved {
		if err := validateOnceApproval(request, answer, resolved); err != nil {
			return ownerDecision{}, err
		}
	}
	return proof, nil
}

func validateOnceApproval(request dialog.Request, answer *dialog.Answer, resolved *dialog.Resolved) error {
	var selected *dialog.Option
	for i := range request.Options {
		option := &request.Options[i]
		if option.Scope != dialog.ScopeOnce || option.Deny || option.Value != "allow" {
			continue
		}
		if answer != nil && option.N == answer.Option || answer == nil && option.Label == resolved.Label {
			if selected != nil {
				return fmt.Errorf("owner approval does not name one allow-once option")
			}
			selected = option
		}
	}
	if selected == nil || selected.Label != resolved.Label {
		return fmt.Errorf("owner approval is not bound to one allow-once option")
	}
	return nil
}
