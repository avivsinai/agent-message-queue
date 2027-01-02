package ownerask

import (
	"os"
	"path/filepath"
	"reflect"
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

// Review of #3420: reconciliation uses each follow's evidence, not global
// request completeness. Uncertainty retains proved state but invents nothing.
func TestRetainedFollowResults(t *testing.T) {
	before := thread.Follow{Record: thread.Entry{ID: "follow"}, State: thread.FollowResult, Result: &thread.Entry{ID: "old"}}
	badFile := []thread.Skipped{{Path: "/root/agents/user/inbox/cur/unrelated.md"}}
	for _, test := range []struct {
		name    string
		current thread.Follow
		want    []thread.Follow
	}{
		{name: "uncertain keeps the old row", current: thread.Follow{Record: thread.Entry{ID: "follow"}, State: thread.FollowCannotTell}, want: []thread.Follow{before}},
		{name: "uncertain does not invent a row", current: thread.Follow{Record: thread.Entry{ID: "other"}, State: thread.FollowCannotTell}, want: []thread.Follow{}},
		{name: "proved end removes the old row despite a gap", current: thread.Follow{Record: thread.Entry{ID: "follow"}, State: thread.FollowEnded}, want: []thread.Follow{}},
		{name: "following removes the old row despite a gap", current: thread.Follow{Record: thread.Entry{ID: "follow"}, State: thread.FollowFollowing}, want: []thread.Follow{}},
		{name: "new result replaces the old row despite a gap", current: thread.Follow{Record: thread.Entry{ID: "follow"}, State: thread.FollowResult, Result: &thread.Entry{ID: "new"}}, want: []thread.Follow{{Record: thread.Entry{ID: "follow"}, State: thread.FollowResult, Result: &thread.Entry{ID: "new"}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := RetainedFollowResults([]thread.Follow{test.current}, []thread.Follow{before}, badFile); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("RetainedFollowResults() = %+v, want %+v", got, test.want)
			}
		})
	}
	for _, test := range []struct {
		name    string
		skipped []thread.Skipped
		want    []thread.Follow
	}{
		{name: "read scan drops an omitted row", want: []thread.Follow{}},
		{name: "unrelated file drops an omitted row", skipped: badFile, want: []thread.Follow{}},
		{name: "matching skipped file retains an omitted row", skipped: []thread.Skipped{{Path: "/root/agents/user/inbox/cur/follow.md"}}, want: []thread.Follow{before}},
		{name: "unread folder retains an omitted row", skipped: []thread.Skipped{{Path: "/root/agents/user/inbox/cur"}}, want: []thread.Follow{before}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := RetainedFollowResults(nil, []thread.Follow{before}, test.skipped); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("RetainedFollowResults() = %+v, want %+v", got, test.want)
			}
		})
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

// Found in review of PR #3408: with a base root and a session root, an
// unreadable sent folder hid follows, left them as they were, or opened an
// ended one again.
func TestOpenUnreadSentFolderLeavesItsFollowsAsCannotTell(t *testing.T) {
	write := func(root, agent, dir string, header format.Header) {
		t.Helper()
		header.Schema, header.Created = 1, "2027-01-02T10:00:00Z"
		raw, err := (format.Message{Header: header, Body: "evidence"}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "agents", agent, dir, header.ID+".md"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	record := func(id, from, to string, fields map[string]any) format.Header {
		return format.Header{ID: id, From: from, To: []string{to}, Thread: "follow/" + id, Kind: format.KindStatus, Notify: format.NotifyPassive, Labels: []string{"pinned"}, Context: map[string]any{"follow": fields}}
	}
	const following, ended, cannotTell = thread.FollowFollowing, thread.FollowEnded, thread.FollowCannotTell
	for _, test := range []struct {
		name, unread string
		want         map[string]thread.FollowState
	}{
		{"all read", "", map[string]thread.FollowState{"by-owner": following, "by-agent": following, "promise": following, "done": ended}},
		{"agent in the session", "s1/agents/builder", map[string]thread.FollowState{"by-owner": cannotTell, "by-agent": cannotTell, "promise": cannotTell, "done": cannotTell}},
		{"owner in the session", "s1/agents/user", map[string]thread.FollowState{"by-owner": cannotTell, "by-agent": cannotTell, "promise": cannotTell, "done": cannotTell}},
		{"owner in the base root", "agents/user", map[string]thread.FollowState{"by-owner": cannotTell, "by-agent": cannotTell, "promise": following, "done": ended}},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := t.TempDir()
			session := filepath.Join(base, "s1")
			for _, root := range []string{base, session} {
				for _, agent := range []string{"builder", "user"} {
					if err := fsq.EnsureAgentDirs(root, agent); err != nil {
						t.Fatal(err)
					}
				}
			}
			request := format.Header{ID: "request", From: "user", To: []string{"builder"}, Thread: "work/deploy", Kind: format.KindTodo}
			byOwner := record("by-owner", "user", "user", map[string]any{"for": "user", "target": "request"})
			end := record("end", "user", "builder", map[string]any{"end": "done"})
			end.Thread = "follow/done"
			write(session, "user", "outbox/sent", request)
			write(session, "builder", "inbox/cur", request)
			write(session, "user", "outbox/sent", end)
			write(session, "builder", "inbox/cur", end)
			write(base, "user", "outbox/sent", byOwner)
			write(base, "user", "inbox/new", byOwner)
			for _, header := range []format.Header{
				record("by-agent", "builder", "user", map[string]any{"for": "user", "target": "request"}),
				record("promise", "builder", "user", map[string]any{"for": "user", "subject": "Ship the fix"}),
				record("done", "builder", "user", map[string]any{"for": "user", "subject": "Ship the docs"}),
			} {
				write(session, "builder", "outbox/sent", header)
				write(session, "user", "inbox/new", header)
			}
			if test.unread != "" {
				sent := filepath.Join(base, filepath.FromSlash(test.unread), "outbox", "sent")
				if err := os.RemoveAll(sent); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(sent, []byte("unreadable directory"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			agents := []string{"builder", "user"}
			found := Open([]thread.ScanRoot{{Root: base, Agents: agents}, {Root: session, Session: "s1", Agents: agents}}, time.Time{}, nil)
			got := map[string]thread.FollowState{}
			for _, follow := range found.Follows {
				got[follow.Record.ID] = follow.State
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("states = %v, want %v", got, test.want)
			}
		})
	}
}
