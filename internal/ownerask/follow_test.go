package ownerask

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestOpenChecksFollowControlsAndScopedCoverage(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"builder", "user", "stranger"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	write := func(agent, dir string, header format.Header) string {
		t.Helper()
		if header.Created == "" {
			header.Created = "2027-01-02T10:00:00Z"
		}
		raw, err := (format.Message{Header: header, Body: "evidence"}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, "agents", agent, dir, header.ID+".md")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	request := format.Header{Schema: 1, ID: "request", From: "builder", To: []string{"user"}, Thread: "work/deploy", Kind: format.KindQuestion}
	follow := format.Header{Schema: 1, ID: "follow", From: "builder", To: []string{"user"}, Thread: "follow/follow", Kind: format.KindStatus, Notify: format.NotifyPassive, Labels: []string{"pinned"}, Context: map[string]any{"follow": map[string]any{"for": "user", "target": "request"}}}
	answer := format.Header{Schema: 1, ID: "answer", From: "user", To: []string{"builder"}, Thread: "work/deploy", Kind: format.KindAnswer, Refs: []string{"request"}}
	write("builder", "outbox/sent", request)
	write("builder", "outbox/sent", follow)
	write("user", "outbox/sent", answer)
	roots := []thread.ScanRoot{{Root: root, Agents: []string{"builder", "user", "stranger"}}}
	assertState := func(want thread.FollowState) {
		t.Helper()
		found := Open(roots, time.Time{}, nil)
		if len(found.Follows) != 1 || found.Follows[0].State != want {
			t.Fatalf("follows = %+v, controls = %+v, coverage = %+v", found.Follows, found.FollowControls, found.FollowCoverage)
		}
	}
	assertState(thread.FollowResult)

	conflict := follow
	conflict.Subject = "different immutable record"
	conflictPath := write("user", "inbox/new", conflict)
	assertState(thread.FollowCannotTell)
	if err := os.Remove(conflictPath); err != nil {
		t.Fatal(err)
	}
	assertState(thread.FollowResult)

	strangerNew := filepath.Join(root, "agents", "stranger", "inbox", "new")
	if err := os.RemoveAll(strangerNew); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(strangerNew, []byte("unreadable directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertState(thread.FollowResult)
	if err := os.Remove(strangerNew); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(strangerNew, 0o700); err != nil {
		t.Fatal(err)
	}

	userNew := filepath.Join(root, "agents", "user", "inbox", "new")
	if err := os.RemoveAll(userNew); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userNew, []byte("unreadable directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertState(thread.FollowCannotTell)
}

func TestOpenUnreadPromiseResultCannotTell(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"builder", "user"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	follow := format.Header{Schema: 1, ID: "promise", From: "builder", To: []string{"user"}, Thread: "follow/promise", Kind: format.KindStatus, Notify: format.NotifyPassive, Labels: []string{"pinned"}, Created: "2027-01-02T10:00:00Z", Context: map[string]any{"follow": map[string]any{"for": "user", "subject": "Ship the fix"}}}
	raw, err := (format.Message{Header: follow, Body: "Ship the fix"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sent := filepath.Join(root, "agents", "builder", "outbox", "sent")
	if err := os.WriteFile(filepath.Join(sent, "promise.md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	roots := []thread.ScanRoot{{Root: root, Agents: []string{"builder", "user"}}}
	if got := Open(roots, time.Time{}, nil).Follows; len(got) != 1 || got[0].State != thread.FollowFollowing {
		t.Fatalf("before unread result: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(sent, "unread-result.md"), []byte("not an AMQ message"), 0o600); err != nil {
		t.Fatal(err)
	}
	found := Open(roots, time.Time{}, nil)
	if len(found.Follows) != 1 || found.Follows[0].State != thread.FollowCannotTell {
		t.Fatalf("unread writer-sent result can change the promise: %+v", found.Follows)
	}
}

func TestOpenPromiseResultMustBeDirectReply(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"builder", "user", "other"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	write := func(header format.Header) {
		t.Helper()
		raw, err := (format.Message{Header: header, Body: "evidence"}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, "agents", header.From, "outbox", "sent", header.ID+".md")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(format.Header{Schema: 1, ID: "promise", From: "builder", To: []string{"user"}, Thread: "follow/promise", Kind: format.KindStatus, Notify: format.NotifyPassive, Labels: []string{"pinned"}, Created: "2027-01-02T10:00:00Z", Context: map[string]any{"follow": map[string]any{"for": "user", "subject": "Ship the fix"}}})
	write(format.Header{Schema: 1, ID: "unrelated-done", From: "builder", To: []string{"other"}, Thread: "work/unrelated", Kind: format.KindStatus, Labels: []string{"done"}, Refs: []string{"promise"}, Created: "2027-01-02T10:01:00Z"})
	found := Open([]thread.ScanRoot{{Root: root, Agents: []string{"builder", "user", "other"}}}, time.Time{}, nil)
	if len(found.Follows) != 1 || found.Follows[0].State != thread.FollowFollowing {
		t.Fatalf("an unrelated done message is not a direct reply: %+v", found.Follows)
	}
}

func TestOpenWithoutFollowDoesNotCheckSettledReplies(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"builder", "user"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	reply := format.Header{Schema: 1, ID: "settled", From: "builder", To: []string{"user"}, Thread: "work/request", Kind: format.KindStatus, Labels: []string{"done"}, Refs: []string{"request"}, Created: "2027-01-02T10:01:00Z"}
	raw, err := (format.Message{Header: reply}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "agents", "builder", "outbox", "sent", "settled.md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// The joined scan proves this duplicate without opening it. A control
	// re-read would expose its malformed contents in follow coverage.
	if err := os.WriteFile(filepath.Join(root, "agents", "user", "inbox", "new", "settled.md"), []byte("not an AMQ message"), 0o600); err != nil {
		t.Fatal(err)
	}
	found := Open([]thread.ScanRoot{{Root: root, Agents: []string{"builder", "user"}}}, time.Time{}, nil)
	if len(found.FollowControls) != 0 || len(found.FollowCoverage.Files) != 0 {
		t.Fatalf("settled reply without a follow was checked again: controls %+v, coverage %+v", found.FollowControls, found.FollowCoverage)
	}
}
