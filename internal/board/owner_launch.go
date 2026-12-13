package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

const OwnerLaunchDone = "done"

func validOwnerLaunchShape(q AnswerRequest) bool {
	if q.Action != ActionCloseSession && q.Action != ActionResumeSession {
		return false
	}
	if !validOwnerActionID(q.ActionID) || !validHandle(q.Session) || q.Item != "" || q.Option != "" || q.Text != "" || q.Handle != "" || q.Kind != "" || q.Model != "" || q.CurrentModel != "" || q.Payload != "" {
		return false
	}
	if q.Reason != "" || q.Disposition != "" || q.PR != "" || q.Expect != "" {
		return false
	}
	return q.Action != ActionCloseSession || q.Generation != ""
}

func ownerLaunchFingerprint(q AnswerRequest) string {
	raw, _ := json.Marshal(struct {
		Version                     int
		Action, Session, Generation string
	}{ownerActionRecordVersion, q.Action, q.Session, q.Generation})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// OwnerLaunchReplay validates a terminal close or resume independently of
// transient launch state. Any other saved state stays indeterminate.
func OwnerLaunchReplay(q AnswerRequest, record OwnerActionRecord) (AnswerResult, bool) {
	wantOutcome := "started"
	if q.Action == ActionCloseSession {
		wantOutcome = "closed"
	}
	outcomeOK := record.Result.Outcome == wantOutcome || q.Action == ActionCloseSession && record.Result.Outcome == "already_closed"
	if record.State != OwnerLaunchDone || !record.Terminal || !outcomeOK || record.Result.ID != q.ActionID || record.Result.ActionID != q.ActionID || record.Result.Recipient != q.Session {
		return AnswerResult{}, false
	}
	result := record.Result
	result.Replayed = true
	return result, true
}
