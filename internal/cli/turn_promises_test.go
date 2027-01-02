package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func writeTurnPromise(t *testing.T, root string, created time.Time) (string, string) {
	t.Helper()
	id, err := format.NewMessageID(created)
	if err != nil {
		t.Fatal(err)
	}
	header := format.Header{Schema: format.CurrentSchema, ID: id, From: "alice", To: []string{"user"}, Thread: "follow/" + id, Kind: format.KindStatus, Notify: format.NotifyPassive, Labels: []string{"pinned"}, Created: created.Format(time.RFC3339Nano), Context: map[string]any{"follow": map[string]any{"for": "user", "subject": "Ship the fix"}}}
	data, err := (format.Message{Header: header}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "agents", "alice", "outbox", "sent", id+".md")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return id, path
}

func TestTurnOwedSubjectPromisesOutliveObligationCutoff(t *testing.T) {
	root := setupReceiptsTestRoot(t)
	if err := fsq.EnsureAgentDirs(root, "user"); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(root, "session1")
	if err := fsq.EnsureAgentDirs(foreign, "bob"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, "agents", "bob", "inbox", "new", "broken.md"), []byte("not an AMQ message"), 0o600); err != nil {
		t.Fatal(err)
	}
	created := time.Now().UTC().Add(-time.Hour)
	id, _ := writeTurnPromise(t, root, created)
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	delivery := openDeliveryRootForCLITest(t, root)
	_, first, err := turnOwedWithPromises(delivery, "alice", "", time.Now().UTC())
	if err != nil || len(first) != 1 || first[0].Record.ID != id || first[0].State != thread.FollowFollowing {
		t.Fatalf("first promises = %+v, %v", first, err)
	}
	_, old, err := turnOwedWithPromises(delivery, "alice", "", time.Now().UTC().Add(15*24*time.Hour))
	if err != nil || len(old) != 1 || old[0].Record.ID != id || old[0].State != thread.FollowFollowing {
		t.Fatalf("promises after cutoff = %+v, %v", old, err)
	}
}

func TestTurnOwedUnreadCachedPromiseCannotTell(t *testing.T) {
	root := setupReceiptsTestRoot(t)
	if err := fsq.EnsureAgentDirs(root, "user"); err != nil {
		t.Fatal(err)
	}
	id, path := writeTurnPromise(t, root, time.Now().UTC())
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	delivery := openDeliveryRootForCLITest(t, root)
	now := time.Now().UTC()
	_, first, err := turnOwedWithPromises(delivery, "alice", "", now)
	if err != nil || len(first) != 1 || first[0].State != thread.FollowFollowing {
		t.Fatalf("first promises = %+v, %v", first, err)
	}
	if err := os.WriteFile(path, []byte("not an AMQ message"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, unread, err := turnOwedWithPromises(delivery, "alice", "", now)
	if err != nil || len(unread) != 1 || unread[0].Record.ID != id || unread[0].State != thread.FollowCannotTell {
		t.Fatalf("unread cached promise = %+v, %v", unread, err)
	}
}

func TestTurnOwedSubjectEndUsesSentProofAfterInboxLoss(t *testing.T) {
	root := setupReceiptsTestRoot(t)
	if err := fsq.EnsureAgentDirs(root, "user"); err != nil {
		t.Fatal(err)
	}
	created := time.Now().UTC()
	id, _ := writeTurnPromise(t, root, created)
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	delivery := openDeliveryRootForCLITest(t, root)
	_, first, err := turnOwedWithPromises(delivery, "alice", "", created)
	if err != nil || len(first) != 1 {
		t.Fatalf("first promises = %+v, %v", first, err)
	}
	endID, err := format.NewMessageID(created.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	end := format.Header{Schema: format.CurrentSchema, ID: endID, From: "user", To: []string{"alice"}, Thread: "follow/" + id, Kind: format.KindStatus, Notify: format.NotifyPassive, Labels: []string{"pinned"}, Refs: []string{id}, Created: created.Add(time.Second).Format(time.RFC3339Nano), Context: map[string]any{"follow": map[string]any{"end": id}}}
	data, err := (format.Message{Header: end}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sent := filepath.Join(root, "agents", "user", "outbox", "sent", endID+".md")
	inbox := filepath.Join(root, "agents", "alice", "inbox", "new", endID+".md")
	for _, path := range []string{sent, inbox} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, ended, err := turnOwedWithPromises(delivery, "alice", "", created.Add(2*time.Second))
	if err != nil || len(ended) != 0 {
		t.Fatalf("ended promises = %+v, %v", ended, err)
	}
	if err := os.Remove(inbox); err != nil {
		t.Fatal(err)
	}
	_, afterLoss, err := turnOwedWithPromises(delivery, "alice", "", created.Add(3*time.Second))
	if err != nil || len(afterLoss) != 0 {
		t.Fatalf("promises after inbox loss = %+v, %v", afterLoss, err)
	}
}
