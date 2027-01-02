package board

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"time"
)

const (
	TeamRequestApprove        = "Approve"
	TeamRequestDecline        = "Decline"
	TeamRequestCheckAgain     = "Check again"
	TeamRequestLaunchPrepared = "launch-prepared"
	TeamRequestStarting       = "starting"
)

// TeamRequestSignoffDigest binds a passkey to one saved request and decision.
// The browser supplies identifiers only; the public request and plan digest
// come from the server journal. Re-preview is a separate creation-time gate.
// TeamRequestReplay returns only a previously committed outcome. It does not
// regenerate a signature or notify the requester again.
func TeamRequestReplay(q AnswerRequest, record OwnerActionRecord) (AnswerResult, bool) {
	request := record.TeamRequest
	if q.Action != ActionTeamCreate || request == nil || !record.Terminal || request.NoticeID == "" || record.ActionID != q.ActionID ||
		q.Option != TeamRequestApprove && q.Option != TeamRequestDecline && q.Option != TeamRequestCheckAgain {
		return AnswerResult{}, false
	}
	outcome := record.Result.Outcome
	if (outcome == "" || outcome == "done") && record.State == "complete" {
		outcome = "created"
	}
	if q.Option == TeamRequestApprove || q.Option == TeamRequestCheckAgain {
		if subtle.ConstantTimeCompare([]byte(q.Expect), []byte(request.PlanDigest)) != 1 ||
			outcome != "created" && outcome != "expired" && outcome != "changed" {
			return AnswerResult{}, false
		}
	} else if outcome != "declined" {
		return AnswerResult{}, false
	}
	result := record.Result
	if result.ID == "" {
		result.ID, result.Thread, result.Recipient = request.NoticeID, request.NoticeThread, request.Requester.Handle
	}
	result.ActionID = record.ActionID
	result.Outcome = outcome
	result.OK = true
	result.Replayed = true
	result.Indeterminate = false
	return result, true
}

func (s Store) TeamRequestSignoffDigest(q AnswerRequest, rootID string, _ time.Time) (string, error) {
	if q.Action != ActionTeamCreate || !validOwnerActionID(q.ActionID) || q.Item != q.ActionID ||
		q.Option != TeamRequestApprove && q.Option != TeamRequestDecline && q.Option != TeamRequestCheckAgain || q.Text != "" || q.Payload != "" ||
		q.Session != "" || q.Handle != "" || q.Kind != "" || q.Generation != "" || q.Disposition != "" ||
		!validSHA256Digest(q.Expect) || rootID == "" {
		return "", errors.New("invalid team request approval")
	}
	record, found, err := s.ReadOwnerAction(q.ActionID)
	if err != nil {
		return "", errors.New("team request is unavailable")
	}
	if !found || record.TeamRequest == nil {
		return "", ErrQuestionClosed
	}
	if record.Terminal || record.State != OwnerActionPending && record.State != TeamRequestLaunchPrepared && record.State != TeamRequestStarting ||
		(record.State == TeamRequestLaunchPrepared || record.State == TeamRequestStarting) && q.Option != TeamRequestCheckAgain ||
		record.State == OwnerActionPending && q.Option == TeamRequestCheckAgain {
		return "", ErrQuestionClosed
	}
	request := record.TeamRequest
	if subtle.ConstantTimeCompare([]byte(q.Expect), []byte(request.PlanDigest)) != 1 {
		return "", errors.New("team plan changed; reload the request")
	}
	decision := q.Option
	if decision == TeamRequestCheckAgain {
		decision = TeamRequestApprove
	}
	return teamRequestSignoffDigest(rootID, q.ActionID, decision, request.Request, request.PlanDigest)
}

func teamRequestSignoffDigest(rootID, actionID, decision string, request TeamCreateRequest, planDigest string) (string, error) {
	canonical, err := json.Marshal(struct {
		Version    string
		ActionID   string
		Decision   string
		Request    TeamCreateRequest
		PlanDigest string
	}{"amq-team-request-signoff-v1", actionID, decision, request, planDigest})
	if err != nil {
		return "", errors.New("team request approval could not be encoded")
	}
	return signoffRootDigest(rootID, canonical), nil
}
