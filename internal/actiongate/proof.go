package actiongate

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// ownerDecision is read from the receiver's first-writer-wins dialog evidence,
// never from a handle or free text supplied by an agent. The dialog package
// owns the request, answer, and resolution files and their exclusive writes.
type ownerDecision struct {
	Approved             bool
	Channel              string
	At                   time.Time
	Dialog               dialog.Request
	OwnerKeyDigest       string
	OwnerChannel         string
	OwnerProofBy         string
	DecisionLabel        string
	Private              bool
	LinkCredentialDigest string
	LinkDocumentDigest   string
}

var (
	errOwnerEvidenceMismatch  = errors.New("owner evidence does not match")
	errOwnerEvidenceMalformed = errors.New("owner evidence is malformed")
)

func ownerEvidenceRefusalReason(err error) string {
	var syntax *json.SyntaxError
	var valueType *json.UnmarshalTypeError
	switch {
	case errors.Is(err, errOwnerEvidenceMismatch):
		return "owner approval evidence does not match the request"
	case errors.Is(err, fs.ErrNotExist):
		return "owner approval evidence is missing"
	case errors.Is(err, errOwnerEvidenceMalformed), errors.As(err, &syntax), errors.As(err, &valueType):
		return "owner approval evidence is malformed"
	default:
		return "owner approval evidence is unreadable"
	}
}

func dialogRequestDigest(request dialog.Request) (string, error) {
	raw, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum(raw)), nil
}

func validateOwnerDecisionForRequest(proof ownerDecision, request Request) error {
	publishedDigest, err := dialogRequestDigest(proof.Dialog)
	if err != nil {
		return fmt.Errorf("%w: dialog content cannot be encoded", errOwnerEvidenceMalformed)
	}
	if proof.Dialog.ID != request.DialogID || proof.Dialog.Session != request.HarnessSession ||
		proof.Dialog.Harness != request.Harness || proof.Dialog.Tool != request.ToolName {
		return fmt.Errorf("%w: dialog identity changed", errOwnerEvidenceMismatch)
	}
	if request.DialogDigest == "" || publishedDigest != request.DialogDigest {
		return fmt.Errorf("%w: dialog content changed", errOwnerEvidenceMismatch)
	}
	if request.OwnerKeyDigest != "" && proof.OwnerKeyDigest != request.OwnerKeyDigest ||
		request.OwnerChannel != "" && proof.OwnerChannel != request.OwnerChannel ||
		request.OwnerProofBy != "" && (proof.OwnerProofBy != request.OwnerProofBy ||
			proof.LinkCredentialDigest != request.LinkCredentialDigest || proof.LinkDocumentDigest != request.LinkDocumentDigest) {
		return fmt.Errorf("%w: owner identity changed", errOwnerEvidenceMismatch)
	}
	if proof.Approved && request.DecidedAt != nil && !proof.At.Equal(*request.DecidedAt) {
		return fmt.Errorf("%w: decision time changed", errOwnerEvidenceMismatch)
	}
	return nil
}

func readOwnerDecisionForRequest(request Request) (ownerDecision, error) {
	proof, err := readOwnerDecisionMode(request.DialogBinding, request.DialogID, request.ID, request.ToolCallID, request.ToolDigest, request.OwnerKeyDigest, request.PrivateDecision)
	if err == nil && proof.Channel == "board" {
		proof.OwnerKeyDigest = request.OwnerKeyDigest
		proof.OwnerChannel = request.OwnerChannel
		proof.OwnerProofBy = request.OwnerProofBy
	}
	return proof, err
}

func validateDialogBindingIdentity(request dialog.Request, dialogID, requestID, toolCallID string) error {
	if request.ID != dialogID || request.ApprovalRequest != requestID || request.ToolCallID != toolCallID {
		return fmt.Errorf("%w: dialog ID, approval request, or tool call", errOwnerEvidenceMismatch)
	}
	return nil
}

func validateOwnerDialogForRequest(dialogRequest dialog.Request, request Request) error {
	if err := validateDialogBindingIdentity(dialogRequest, request.DialogID, request.ID, request.ToolCallID); err != nil {
		return err
	}
	if dialogRequest.Tool != request.ToolName {
		return fmt.Errorf("%w: dialog tool changed", errOwnerEvidenceMismatch)
	}
	return validateOwnerDecisionForRequest(ownerDecision{Dialog: dialogRequest,
		OwnerKeyDigest: request.OwnerKeyDigest, OwnerChannel: request.OwnerChannel, OwnerProofBy: request.OwnerProofBy,
		LinkCredentialDigest: request.LinkCredentialDigest, LinkDocumentDigest: request.LinkDocumentDigest}, request)
}

func readOwnerDecision(bindingName, dialogID, requestID, toolCallID string) (ownerDecision, error) {
	return readOwnerDecisionMode(bindingName, dialogID, requestID, toolCallID, "", "", false)
}

func readOwnerDecisionMode(bindingName, dialogID, requestID, toolCallID, toolDigest, ownerKeyDigest string, requirePrivate bool) (ownerDecision, error) {
	dir, err := dialog.DirRead(bindingName)
	if err != nil {
		return ownerDecision{}, err
	}
	_, request, answer, outcome, err := dialog.Lookup(dir, dialogID)
	if err != nil {
		return ownerDecision{}, err
	}
	if err := validateDialogBindingIdentity(request, dialogID, requestID, toolCallID); err != nil {
		return ownerDecision{}, err
	}
	evidence, found, err := dialog.ReadOwnerDecision(dir, dialogID)
	if err != nil {
		return ownerDecision{}, err
	}
	resolved := &evidence
	if !found && requirePrivate {
		return ownerDecision{}, fmt.Errorf("%w: private owner decision is missing", fs.ErrNotExist)
	}
	if !found {
		// State written before decisions/ used the visible resolution as proof.
		// New requests never take this path; the mirror can move that outcome
		// before the gate has decided.
		resolved = outcome
	}
	if resolved == nil {
		return ownerDecision{}, fmt.Errorf("%w: owner decision is not resolved", fs.ErrNotExist)
	}
	if resolved.ID != dialogID {
		return ownerDecision{}, fmt.Errorf("%w: resolution ID", errOwnerEvidenceMismatch)
	}
	if resolved.At.IsZero() {
		return ownerDecision{}, fmt.Errorf("%w: resolution time is zero", errOwnerEvidenceMalformed)
	}
	if answer != nil && answer.ID != dialogID {
		return ownerDecision{}, fmt.Errorf("%w: owner answer differs from the dialog", errOwnerEvidenceMismatch)
	}
	var approved bool
	switch resolved.Outcome {
	case dialog.OutcomeAllowed:
		approved = true
	case dialog.OutcomeDenied:
		approved = false
	default:
		return ownerDecision{}, fmt.Errorf("%w: dialog result is not an owner approval choice", errOwnerEvidenceMalformed)
	}
	proof := ownerDecision{Approved: approved, At: resolved.At, Dialog: request, DecisionLabel: resolved.Label, Private: found}
	switch resolved.By {
	case dialog.ByBuzz:
		// Owner is installed only after an authenticated owner command in this
		// binding. A bare Buzz-looking sender name is not sufficient.
		owner, err := dialog.ReadOwner(bindingName)
		if err != nil {
			return ownerDecision{}, fmt.Errorf("verified owner record: %w", err)
		}
		if owner.PubKey == "" || owner.Channel == "" {
			return ownerDecision{}, fmt.Errorf("%w: verified owner record is incomplete", errOwnerEvidenceMalformed)
		}
		proof.Channel = "buzz"
		proof.OwnerKeyDigest = hex.EncodeToString(sum([]byte(owner.PubKey)))
		proof.OwnerChannel = owner.Channel
		proof.OwnerProofBy = dialog.ByBuzz
	case dialog.ByBoard:
		if resolved.Outcome == dialog.OutcomeDenied {
			if err := validateBoardEvidence(bindingName, dialogID, requestID, toolCallID, request, answer, resolved); err != nil {
				return ownerDecision{}, err
			}
		} else {
			if toolDigest == "" {
				return ownerDecision{}, fmt.Errorf("%w: board approval has no tool digest", errOwnerEvidenceMismatch)
			}
			if err := validateBoardEvidenceDigest(bindingName, dialogID, requestID, toolCallID, request, answer, resolved, toolDigest, ownerKeyDigest); err != nil {
				return ownerDecision{}, err
			}
		}
		proof.Channel = "board"
	case dialog.ByLink:
		owner, err := dialog.ReadOwner(bindingName)
		if err != nil {
			return ownerDecision{}, fmt.Errorf("verified linked-owner record: %w", err)
		}
		if owner.PubKey == "" || owner.Channel == "" {
			return ownerDecision{}, fmt.Errorf("%w: verified linked-owner record is incomplete", errOwnerEvidenceMalformed)
		}
		if answer == nil || answer.By != dialog.ByLink || answer.Credential == "" || answer.DocumentDigest == "" || answer.ID != dialogID {
			return ownerDecision{}, fmt.Errorf("%w: linked-owner evidence is incomplete", errOwnerEvidenceMalformed)
		}
		proof.Channel = "buzz"
		proof.OwnerKeyDigest = hex.EncodeToString(sum([]byte(owner.PubKey)))
		proof.OwnerChannel = owner.Channel
		proof.OwnerProofBy = dialog.ByLink
		proof.LinkCredentialDigest = hex.EncodeToString(sum([]byte(answer.Credential)))
		proof.LinkDocumentDigest = hex.EncodeToString(sum([]byte(answer.DocumentDigest)))
	default:
		return ownerDecision{}, fmt.Errorf("%w: owner channel is not permitted", errOwnerEvidenceMismatch)
	}
	if proof.Approved {
		if err := validateOnceApproval(request, answer, resolved); err != nil {
			return ownerDecision{}, fmt.Errorf("%w: %v", errOwnerEvidenceMalformed, err)
		}
	}
	return proof, nil
}

func readPublishedApprovalOutcome(bindingName, dialogID string) (dialog.Resolved, error) {
	dir, err := dialog.DirRead(bindingName)
	if err != nil {
		return dialog.Resolved{}, err
	}
	outcome, found, err := dialog.ReadResolved(dir, dialogID)
	if err != nil {
		return dialog.Resolved{}, err
	}
	if !found {
		return dialog.Resolved{}, fs.ErrNotExist
	}
	return outcome, nil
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
