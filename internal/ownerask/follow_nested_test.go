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

// Regression: a base root contains its session roots. An unread writer-sent
// folder belongs to the deepest root, and the owner's remaining copy still
// names a subject promise's writer session.
func TestOpenNestedRootUnreadableWriterSentFailsClosed(t *testing.T) {
	base := t.TempDir()
	child := filepath.Join(base, "s1")
	for _, root := range []string{base, child} {
		for _, agent := range []string{"builder", "user"} {
			if err := fsq.EnsureAgentDirs(root, agent); err != nil {
				t.Fatal(err)
			}
		}
	}
	write := func(root, agent, dir string, header format.Header) {
		t.Helper()
		header.Schema = 1
		header.Created = "2027-01-02T10:00:00Z"
		header.Kind = format.KindStatus
		header.Notify = format.NotifyPassive
		raw, err := (format.Message{Header: header, Body: "evidence"}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "agents", agent, dir, header.ID+".md"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	request := format.Header{ID: "request", From: "builder", To: []string{"user"}, Thread: "work/deploy", Kind: format.KindQuestion}
	promise := format.Header{ID: "promise", From: "builder", To: []string{"user"}, Thread: "follow/promise", Labels: []string{"pinned"}, Context: map[string]any{"follow": map[string]any{"for": "user", "subject": "Ship the fix"}}}
	follow := format.Header{ID: "follow", From: "builder", To: []string{"user"}, Thread: "follow/request", Labels: []string{"pinned"}, Context: map[string]any{"follow": map[string]any{"for": "user", "target": "request"}}}
	for _, header := range []format.Header{request, promise, follow} {
		write(child, "builder", "outbox/sent", header)
		write(child, "user", "inbox/new", header)
	}
	sent := filepath.Join(child, "agents", "builder", "outbox", "sent")
	if err := os.RemoveAll(sent); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sent, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	found := Open([]thread.ScanRoot{
		{Root: base, Agents: []string{"builder", "user"}},
		{Session: "s1", Root: child, Agents: []string{"builder", "user"}},
	}, time.Time{}, nil)
	if len(found.Follows) != 2 {
		t.Fatalf("follows = %+v, coverage = %+v", found.Follows, found.FollowCoverage)
	}
	for _, row := range found.Follows {
		if row.State != thread.FollowCannotTell {
			t.Errorf("%s state = %s, want %s; coverage = %+v", row.Record.ID, row.State, thread.FollowCannotTell, found.FollowCoverage)
		}
	}
}
