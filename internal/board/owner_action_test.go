package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Review of this change: a terminal record and the send-only terminal state are fixed.
func TestOwnerActionTerminalStateCannotMove(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	q := AnswerRequest{Action: ActionSendHandle, ActionID: ownerSendStoreActionID("0123456789ab"), Handle: "worker", Kind: "todo", Text: "unchanged"}
	if _, found, err := store.ReserveOwnerAction(q, OwnerActionPending); err != nil || found {
		t.Fatalf("reserve: found %v error %v", found, err)
	}
	if err := store.CommitOwnerAction(q, OwnerActionPending, "prepared", AnswerResult{ActionID: q.ActionID}, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitOwnerAction(q, "prepared", "applied", AnswerResult{ActionID: q.ActionID}, nil, true); err == nil {
		t.Fatal("terminal record advanced")
	}
	record, found, err := store.LookupOwnerAction(q)
	if err != nil || !found || record.State != "prepared" || !record.Terminal {
		t.Fatalf("terminal record changed: %+v, found %t, error %v", record, found, err)
	}

	other := q
	other.Action, other.ActionID = "team.create", ownerSendStoreActionID("aaaaaaaaaaaa")
	if _, _, err := store.ReserveOwnerAction(other, OwnerSendSent); err == nil {
		t.Fatal("another action reserved the send.handle terminal state")
	}
}

func TestOwnerActionSendRecordKeepsLegacyBytes(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	q := AnswerRequest{Action: ActionSendHandle, ActionID: "A-01c8f3a6-0123456789ab", Handle: "worker", Kind: "todo", Text: "unchanged"}
	if _, found, err := store.ReserveOwnerAction(q, OwnerActionPending); err != nil || found {
		t.Fatalf("reserve: found %v error %v", found, err)
	}
	result := AnswerResult{ID: "message-1", Recipient: "worker", Thread: "p2p/user__worker", ActionID: q.ActionID}
	if err := store.CommitOwnerAction(q, OwnerActionPending, OwnerSendSent, result, nil, false); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(store.Dir, "owner-actions", q.ActionID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	const expected = `{
  "version": 1,
  "action_id": "A-01c8f3a6-0123456789ab",
  "fingerprint": "5e59639da83988335c57503efb76297f176ec2af4cdf299258fb77a75e6b0a9a",
  "state": "sent",
  "result": {
    "recipient": "worker",
    "id": "message-1",
    "thread": "p2p/user__worker",
    "action_id": "A-01c8f3a6-0123456789ab"
  }
}
`
	if string(raw) != expected {
		t.Fatalf("send.handle record changed:\n%s\nwant:\n%s", raw, expected)
	}
}

func TestOwnerActionCommitStoresActionPayload(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	q := AnswerRequest{Action: ActionSendHandle, ActionID: ownerSendStoreActionID("0123456789ab"), Handle: "worker", Kind: "todo", Text: "unchanged"}
	if _, found, err := store.ReserveOwnerAction(q, OwnerActionPending); err != nil || found {
		t.Fatalf("reserve: found %v error %v", found, err)
	}
	payload := json.RawMessage(`{"preview":{"digest":"abc123"}}`)
	if err := store.CommitOwnerAction(q, OwnerActionPending, "prepared", AnswerResult{ActionID: q.ActionID}, payload, false); err != nil {
		t.Fatal(err)
	}
	record, found, err := store.LookupOwnerAction(q)
	var decoded struct {
		Preview struct{ Digest string } `json:"preview"`
	}
	decodeErr := json.Unmarshal(record.Payload, &decoded)
	if err != nil || !found || record.State != "prepared" || record.Terminal || decodeErr != nil || decoded.Preview.Digest != "abc123" || record.Result.ActionID != q.ActionID {
		t.Fatalf("saved action = %+v, found %t, error %v, payload error %v", record, found, err, decodeErr)
	}
}
