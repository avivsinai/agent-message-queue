package board

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func ownerSendStoreActionID(suffix string) string {
	return fmt.Sprintf("A-%08x-%s", time.Now().UTC().Unix()/60, suffix)
}

func TestOwnerSendActionExpiresAfterRetention(t *testing.T) {
	now := time.Now().UTC()
	old := fmt.Sprintf("A-%08x-0123456789ab", now.Add(-prunedIDHorizon-time.Hour).Unix()/60)
	if !OwnerActionExpired(old, now) || OwnerActionExpired(ownerSendStoreActionID("0123456789ab"), now) {
		t.Fatal("expired and current action ids are not distinguished at the retention horizon")
	}
}

func TestOwnerSendPruneKeepsIndeterminateRecords(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	sent := AnswerRequest{Action: ActionSendHandle, ActionID: ownerSendStoreActionID("0123456789ab"), Handle: "worker", Kind: "todo", Text: "sent"}
	if _, replay, err := store.ReserveOwnerAction(sent, OwnerActionPending); err != nil || replay {
		t.Fatalf("reserve sent: %v %v", replay, err)
	}
	if err := store.CommitOwnerAction(sent, OwnerActionPending, OwnerSendSent, AnswerResult{ID: "message-1", Recipient: "worker", Thread: "p2p/user__worker", ActionID: sent.ActionID}, nil, false); err != nil {
		t.Fatal(err)
	}
	pending := sent
	pending.ActionID, pending.Text = ownerSendStoreActionID("aaaaaaaaaaaa"), "perhaps sent"
	if _, replay, err := store.ReserveOwnerAction(pending, OwnerActionPending); err != nil || replay {
		t.Fatalf("reserve pending: %v %v", replay, err)
	}
	old := time.Now().Add(-prunedIDHorizon - time.Hour)
	for _, id := range []string{sent.ActionID, pending.ActionID} {
		path := filepath.Join(store.Dir, "owner-actions", id+".json")
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	corruptID := ownerSendStoreActionID("ffffffffffff")
	corrupt := filepath.Join(store.Dir, "owner-actions", corruptID+".json")
	if _, err := store.writeFile(filepath.Join("owner-actions", corruptID+".json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(corrupt, old, old); err != nil {
		t.Fatal(err)
	}
	// Review #2006: this ordinary small publication must invoke the journal's
	// own age-based cleanup, without unrelated history crossing a limit.
	if _, err := store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: acquisitionTestInput(t.TempDir(), time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.Dir, "owner-actions", sent.ActionID+".json")); !os.IsNotExist(err) {
		t.Fatalf("old completed attempt was not pruned: %v", err)
	}
	for _, id := range []string{pending.ActionID, corruptID} {
		if _, err := os.Stat(filepath.Join(store.Dir, "owner-actions", id+".json")); err != nil {
			t.Fatalf("indeterminate attempt %s was pruned: %v", id, err)
		}
	}
}

func TestOwnerSendPruneSkipsLinkedDirectory(t *testing.T) {
	outside := Store{Dir: t.TempDir()}
	q := AnswerRequest{Action: ActionSendHandle, ActionID: ownerSendStoreActionID("0123456789ab"), Handle: "worker", Kind: "todo", Text: "sent"}
	if _, replay, err := outside.ReserveOwnerAction(q, OwnerActionPending); err != nil || replay {
		t.Fatalf("reserve sent record: %v %v", replay, err)
	}
	if err := outside.CommitOwnerAction(q, OwnerActionPending, OwnerSendSent, AnswerResult{ID: "message-1", Recipient: "worker", Thread: "p2p/user__worker", ActionID: q.ActionID}, nil, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(outside.Dir, "owner-actions", q.ActionID+".json")
	old := time.Now().Add(-prunedIDHorizon - time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Symlink(outside.Dir, filepath.Join(root, "owner-actions")); err != nil {
		t.Fatal(err)
	}
	(Store{Dir: root}).pruneOwnerActions(time.Now())
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("prune followed owner-actions symlink and removed the record: %v", err)
	}
}
