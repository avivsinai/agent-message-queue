package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

// A work dispatch record written by a released board (v0.290) passes the
// strict record read, so Teams model requests, coder removal and the prune
// keep working while such a record is on disk.
func TestReleasedDispatchRecordKeepsTeamActionsReadable(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	dispatchID := ownerSendStoreActionID("d15ba7c40001")
	item := "gh:owner/repo#142"
	// The exact shape v0.290 wrote with MarshalIndent for a done work dispatch.
	released := `{
  "version": 1,
  "action_id": "` + dispatchID + `",
  "fingerprint": "6f1e0c3a9b2d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7",
  "state": "done",
  "result": {
    "recipient": "coder-1",
    "id": "msg-1700000000000-1",
    "thread": "work/` + strings.Repeat("ab", 32) + `",
    "action_id": "` + dispatchID + `",
    "item": "` + item + `",
    "assignee": "coder-1",
    "tracker": "github",
    "bus_closed": true,
    "ok": true
  },
  "terminal": true
}
`
	dir := filepath.Join(store.Dir, "owner-actions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, dispatchID+".json"), []byte(released), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.readOwnerAction(dispatchID); err != nil || !found {
		t.Fatalf("released dispatch record: found %v, err %v", found, err)
	}

	// A model request next to it still reads.
	q := AnswerRequest{Action: ActionChangeModel, ActionID: ownerSendStoreActionID("0123456789ab"), Session: "team-one", Handle: "coder", Kind: "question", Model: "fast", CurrentModel: "opus"}
	if _, replay, err := store.ReserveOwnerSend(q, "lead"); err != nil || replay {
		t.Fatalf("reserve model request: %v %v", replay, err)
	}
	if err := store.CompleteOwnerSend(q, AnswerResult{ID: "message-1", Recipient: "lead", Thread: ownerRecipientThread("lead"), ActionID: q.ActionID}); err != nil {
		t.Fatal(err)
	}
	requests, err := store.readModelChanges()
	if err != nil || len(requests) != 1 || requests[0].Lead != "lead" {
		t.Fatalf("model requests with a released dispatch record = %+v, %v", requests, err)
	}

	// Coder removal still checks earlier removals.
	removal := AnswerRequest{Action: ActionRemoveCoder, ActionID: ownerSendStoreActionID("abc123abc123"), Session: "alpha", Handle: "worker-1", Kind: "question"}
	scope := OwnerModelChange{Session: removal.Session, Handle: removal.Handle, Lead: "captain", IdentityObservedAt: "2026-12-10T12:00:00.123456789Z", RecordCreatedUTC: "2026-12-10T11:00:00Z"}
	if _, found, err := store.FindOwnerCoderRemoval(scope); err != nil || found {
		t.Fatalf("coder removal lookup with a released dispatch record: found %v, err %v", found, err)
	}
	if _, replay, err := store.ReserveOwnerCoderRemoval(removal, scope); err != nil || replay {
		t.Fatalf("reserve coder removal: replay %v, err %v", replay, err)
	}
	if pending, found, err := store.FindOwnerCoderRemoval(scope); err != nil || !found || pending.ActionID != removal.ActionID {
		t.Fatalf("pending coder removal = %+v, found %v, err %v", pending, found, err)
	}
}
