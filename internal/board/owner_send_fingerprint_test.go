package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
)

// Ordinary owner-send journals predate typed context. Their fingerprints
// must stay valid across later releases.
func TestOwnerSendFingerprintKeepsLegacyShape(t *testing.T) {
	q := AnswerRequest{Action: ActionSendHandle, Session: "", Handle: "worker", Kind: "todo", Text: "Check"}
	legacy, err := json.Marshal(struct {
		Version                 int
		Action, Session, Handle string
		Kind, Text              string
	}{ownerActionRecordVersion, q.Action, q.Session, q.Handle, q.Kind, q.Text})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(legacy)
	if got, want := ownerSendFingerprint(q), hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("legacy fingerprint = %s, want %s", got, want)
	}
}
