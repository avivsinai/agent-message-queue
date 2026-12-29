package machineagent

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The phone shows the same owner requests as amq owner list: it reads every
// session of the project, counts a missing earlier message as settled, keeps
// a request open after the cutoff and while its file cannot be read, and
// shows only the options of a valid decision block.
func TestAskPostFollowsTheOwnerList(t *testing.T) {
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"a request to the owner in another session is posted and closes there", func(t *testing.T) {
			f := standalone(t)
			base := filepath.Join(canonicalTempDir(t), ".agent-mail")
			b := liveSessionAt(t, "alpha", filepath.Join(base, "s1"))
			activeChannel(t, f.s, b, machineChanA)
			f.groupState(t, machineChanA)
			other := filepath.Join(base, "s2")
			h := askQuestionTo(t, b, other)
			f.s.askTick(time.Now())
			posts := f.agentMessages(machineChanA)
			if len(posts) != 1 || !strings.Contains(posts[0].Content, h.Subject) {
				t.Fatalf("posts = %+v, want the request", posts)
			}
			settleSessionQuestionInChat(t, other, h)
			f.s.askTick(time.Now())
			edits := f.agentEdits(machineChanA, posts[0].ID)
			if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ settled in chat") {
				t.Fatalf("edits = %+v, want the post settled in chat", edits)
			}
		}},
		{"a follow-up whose earlier message is missing is posted", func(t *testing.T) {
			f, root, h := sessionQuestion(t)
			missing, err := format.NewMessageID(time.Now().Add(-time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			h.Refs = []string{missing}
			rewriteDecisionOpener(t, root, h)
			f.s.askTick(time.Now())
			if posts := f.agentMessages(machineChanA); len(posts) != 1 || !strings.Contains(posts[0].Content, h.Subject) {
				t.Fatalf("posts = %+v, want the follow-up", posts)
			}
		}},
		{"a request past the cutoff keeps its post open", func(t *testing.T) {
			f, _, h := sessionQuestion(t)
			f.s.askTick(time.Now())
			posts := f.agentMessages(machineChanA)
			if len(posts) != 1 {
				t.Fatalf("posts = %d, want one", len(posts))
			}
			// A restarted worker reads the mail again, after the cutoff.
			newMachineServer(t, f).askTick(time.Now().Add(thread.DefaultObligationMaxAge + time.Hour))
			if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 0 {
				t.Fatalf("edits = %+v, want the post left open", edits)
			}
			askRecordOpen(t, f, h.ID)
		}},
		{"an unreadable request keeps its post open and unedited", func(t *testing.T) {
			f, root, h := sessionQuestion(t)
			f.s.askTick(time.Now())
			posts := f.agentMessages(machineChanA)
			if len(posts) != 1 {
				t.Fatalf("posts = %d, want one", len(posts))
			}
			path := filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), h.ID+".md")
			good, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			replaceAskFile(t, path, []byte("not a message\n"))
			f.s.askTick(time.Now())
			if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 0 {
				t.Fatalf("edits = %+v, want the post left as it was", edits)
			}
			askRecordOpen(t, f, h.ID)
			replaceAskFile(t, path, good)
			f.s.askTick(time.Now())
			if posts := f.agentMessages(machineChanA); len(posts) != 1 || len(f.agentEdits(machineChanA, posts[0].ID)) != 0 {
				t.Fatalf("posts = %+v, want the one post, not edited", posts)
			}
		}},
		{"a decision block that is not valid shows no options", func(t *testing.T) {
			f, root, h := sessionDecisionQuestion(t)
			// A task reference holds no white space.
			h.Context[format.TaskRefKey] = "task 7"
			rewriteDecisionOpener(t, root, h)
			f.s.askTick(time.Now())
			posts := f.agentMessages(machineChanA)
			if len(posts) != 1 || strings.Contains(posts[0].Content, "Options:") {
				t.Fatalf("posts = %+v, want one post without options", posts)
			}
			if record := askRecordOpen(t, f, h.ID); record.Decision != nil {
				t.Fatalf("record decision = %+v, want none", record.Decision)
			}
		}},
	} {
		t.Run(row.name, row.run)
	}
}

// The mail is read again only when a mail folder changed, or a minute after
// a read that skipped a file. A step between those uses the last read. AMQ
// never rewrites a message in place, so each rewrite below changes no folder,
// and only a full read can see it.
func TestAskReadsMailOnlyAfterAFolderChangeOrASkip(t *testing.T) {
	t.Run("a step that retries a post reads no mail", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		var down atomic.Bool
		down.Store(true)
		f.postsOffline(&down, nil)
		time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
		f.s.askTick(time.Now())
		if posts := f.agentMessages(machineChanA); len(posts) != 0 {
			t.Fatalf("posts = %d while offline, want none", len(posts))
		}
		h.To = []string{"other"}
		rewriteDecisionOpener(t, root, h)
		down.Store(false)
		f.s.askTick(time.Now())
		if posts := f.agentMessages(machineChanA); len(posts) != 1 {
			t.Fatalf("posts = %d, want the post from the last read", len(posts))
		}
	})
	t.Run("a read that skipped a file is read again a minute later", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		later, err := format.NewMessageID(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), later+".md")
		if err := os.WriteFile(path, []byte("not a message yet\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
		now := time.Now()
		f.s.askTick(now)
		h.ID, h.Subject = later, "And the docs?"
		rewriteDecisionOpener(t, root, h)
		f.s.askTick(now.Add(30 * time.Second))
		if posts := f.agentMessages(machineChanA); len(posts) != 1 {
			t.Fatalf("posts = %d before the minute, want only the first request", len(posts))
		}
		f.s.askTick(now.Add(sessionViewReconcile + time.Second))
		if posts := f.agentMessages(machineChanA); len(posts) != 2 {
			t.Fatalf("posts = %d after the minute, want the second request too", len(posts))
		}
	})
}

// askQuestionTo writes a question from b's handle to the owner in the
// session at other, as amq send --session does: the sender's copy stays in
// b's root, and the owner's copy lands in other.
func askQuestionTo(t *testing.T, b binding.Binding, other string) format.Header {
	t.Helper()
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	h := format.Header{Schema: format.CurrentSchema, ID: id, From: b.Handle, To: []string{thread.HumanHandle},
		Thread: "p2p/agent__user", Kind: format.KindQuestion, Subject: "When do we ship?",
		ReplyTo: b.Handle + "@" + filepath.Base(b.Root), Created: now.UTC().Format(time.RFC3339Nano)}
	data, err := (format.Message{Header: h, Body: "Tomorrow?"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ root, handle, dir string }{
		{b.Root, b.Handle, fsq.AgentOutboxSent(b.Root, b.Handle)},
		{other, thread.HumanHandle, fsq.AgentInboxNew(other, thread.HumanHandle)},
		{other, b.Handle, ""}, // the chat reply that settles it goes to this mailbox
	} {
		if err := fsq.EnsureAgentDirs(c.root, c.handle); err != nil {
			t.Fatal(err)
		}
		if c.dir == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(c.dir, id+".md"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

// replaceAskFile replaces path with data by a rename, as a new copy lands.
func replaceAskFile(t *testing.T, path string, data []byte) {
	t.Helper()
	tmp := filepath.Join(filepath.Dir(filepath.Dir(path)), "tmp", filepath.Base(path))
	if err := os.MkdirAll(filepath.Dir(tmp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// askRecordOpen fails unless the ask record of id is still open.
func askRecordOpen(t *testing.T, f *standaloneFixture, id string) askPost {
	t.Helper()
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	records, err := readAskPosts(f.s.askDir(route.Name))
	if err != nil {
		t.Fatal(err)
	}
	record, ok := records[id]
	if !ok {
		t.Fatalf("records = %+v, want %s still open", records, id)
	}
	return record
}
