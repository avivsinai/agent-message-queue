package board

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
)

// OwnerFollowEndPayload is the complete browser authority for Got it or Stop.
// The server resolves the writer, session, recipient, thread, and result from
// its proved follow facts; none of them is browser-supplied routing.
type OwnerFollowEndPayload struct {
	FollowID string `json:"follow_id"`
	Stop     bool   `json:"stop,omitempty"`
}

func DecodeOwnerFollowEnd(q AnswerRequest) (OwnerFollowEndPayload, bool) {
	var payload OwnerFollowEndPayload
	if q.Action != ActionOwnerFollowEnd || q.Item != "" || q.Option != "" || q.Text != "" ||
		q.Session != "" || q.Handle != "" || q.Kind != "" || q.Disposition != "" ||
		q.Generation != "" || q.Model != "" || q.CurrentModel != "" || q.Reason != "" ||
		q.PR != "" || q.Expect != "" || len(q.Context) != 0 || len(q.Labels) != 0 ||
		q.Payload == "" || len(q.Payload) > 4096 || !validOwnerActionID(q.ActionID) {
		return payload, false
	}
	decoder := json.NewDecoder(bytes.NewBufferString(q.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return OwnerFollowEndPayload{}, false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return OwnerFollowEndPayload{}, false
	}
	if !messageIDRe.MatchString(payload.FollowID) {
		return OwnerFollowEndPayload{}, false
	}
	return payload, true
}

func ownerFollowEndFingerprint(q AnswerRequest) string {
	payload, _ := DecodeOwnerFollowEnd(q)
	raw, _ := json.Marshal(struct {
		Version int
		Action  string
		Payload OwnerFollowEndPayload
	}{ownerActionRecordVersion, q.Action, payload})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
