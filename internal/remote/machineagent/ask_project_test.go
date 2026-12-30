package machineagent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailprompt"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The phone shows the same owner requests as amq owner list: it reads every
// session of the project, counts a missing earlier message as settled, keeps
// a request open after the cutoff and while its file cannot be read, and
// shows only the options of a valid decision block.
func TestAskPostFollowsTheOwnerList(t *testing.T) {
	t.Run("a request to the owner in another session is posted and closes there", func(t *testing.T) {
		f := standalone(t)
		base := filepath.Join(canonicalTempDir(t), ".agent-mail")
		b := liveSessionAt(t, "alpha", filepath.Join(base, "s1"))
		activeChannel(t, f.s, b, machineChanA)
		f.groupState(t, machineChanA)
		other := filepath.Join(base, "s2")
		h := askQuestionTo(t, b, other, nil)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 || !strings.Contains(posts[0].Content, h.Subject) {
			t.Fatalf("posts = %+v, want the request", posts)
		}
		settleSessionQuestionInChat(t, other, h)
		f.s.askTick(askStill())
		edits := f.agentEdits(machineChanA, posts[0].ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ settled in chat") {
			t.Fatalf("edits = %+v, want the post settled in chat", edits)
		}
	})
	t.Run("a follow-up whose earlier message is missing is posted", func(t *testing.T) {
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
	})
	t.Run("a request past the cutoff keeps its post open", func(t *testing.T) {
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
	})
	t.Run("a late answer closes the post of a request 16 days old", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		later := time.Now().Add(16 * 24 * time.Hour)
		f.s.askTick(later)
		askOwnerAnswers(t, root, h)
		f.s.askTick(later.Add(time.Minute))
		edits := f.agentEdits(machineChanA, posts[0].ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Answered") {
			t.Fatalf("edits = %+v, want the post answered", edits)
		}
		// The closed record is pruned, though its request stays in the read.
		f.s.askTick(later.Add(25 * time.Hour))
		route, _ := f.s.channelRoute(machineChanA)
		if _, err := os.Lstat(filepath.Join(f.s.askDir(route.Name), "done", h.ID+".json")); !os.IsNotExist(err) {
			t.Fatalf("closed record: %v, want it pruned", err)
		}
		if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 1 {
			t.Fatalf("edits = %+v, want only the answer", edits)
		}
	})
	t.Run("an unreadable request keeps its post open and unedited", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		dir := fsq.AgentInboxNew(root, thread.HumanHandle)
		good, err := os.ReadFile(filepath.Join(dir, h.ID+".md"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fsq.WriteFileAtomicFollowLinks(dir, h.ID+".md", []byte("not a message\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.s.askTick(askStill())
		if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want the post left as it was", edits)
		}
		askRecordOpen(t, f, h.ID)
		if _, err := fsq.WriteFileAtomicFollowLinks(dir, h.ID+".md", good, 0o600); err != nil {
			t.Fatal(err)
		}
		f.s.askTick(askStill())
		if posts := f.agentMessages(machineChanA); len(posts) != 1 || len(f.agentEdits(machineChanA, posts[0].ID)) != 0 {
			t.Fatalf("posts = %+v, want the one post, not edited", posts)
		}
	})
	t.Run("a post follows its request after the seat moves to another session", func(t *testing.T) {
		f := standalone(t)
		base := filepath.Join(canonicalTempDir(t), ".agent-mail")
		b := liveSessionAt(t, "alpha", filepath.Join(base, "s1"))
		activeChannel(t, f.s, b, machineChanA)
		f.groupState(t, machineChanA)
		h := askQuestionTo(t, b, b.Root, nil)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		// The seat keeps its name in its new session.
		activeChannel(t, f.s, liveSessionAt(t, "alpha", filepath.Join(base, "s2")), machineChanA)
		id, err := format.NewMessageID(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		writeAskSent(t, b.Root, thread.HumanHandle, format.Header{Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle,
			To: []string{b.Handle}, Thread: h.Thread, Subject: "Re: " + h.Subject, Kind: format.KindAnswer, Refs: []string{h.ID},
			Created: time.Now().UTC().Format(time.RFC3339Nano)})
		f.s.askTick(askStill())
		edits := f.agentEdits(machineChanA, posts[0].ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Answered") {
			t.Fatalf("edits = %+v, want the post answered", edits)
		}
	})
	t.Run("a request from the same handle in another session is not posted", func(t *testing.T) {
		f := standalone(t)
		base := filepath.Join(canonicalTempDir(t), ".agent-mail")
		b := liveSessionAt(t, "alpha", filepath.Join(base, "s1"))
		activeChannel(t, f.s, b, machineChanA)
		f.groupState(t, machineChanA)
		// Another seat with the same handle works in s2.
		other := filepath.Join(base, "s2")
		if err := fsq.EnsureAgentDirs(other, b.Handle); err != nil {
			t.Fatal(err)
		}
		askQuestionTo(t, binding.Binding{Root: other, Handle: b.Handle}, other, nil)
		f.s.askTick(time.Now())
		if posts := f.agentMessages(machineChanA); len(posts) != 0 {
			t.Fatalf("posts = %+v, want none", posts)
		}
	})
	t.Run("the record of a request that left the read is pruned after 30 days", func(t *testing.T) {
		f, h, post := askLeftTheRead(t)
		prune := askRefusedPrune(t, f, h)
		// A refusal at two daily prunes lets the record go without the edit,
		// and says so.
		logs := captureStderr(t, func() { f.s.askTick(prune.Add(24 * time.Hour)) })
		if !strings.Contains(logs, "the relay refused its expired edit twice") {
			t.Fatalf("logs = %q, want the open post logged", logs)
		}
		if _, found, err := readAskPost(f.s.askDir("alpha"), h.ID); found || err != nil || len(f.s.asks.refused) != 0 {
			t.Fatalf("record found %v, err %v, refusals %v; want it pruned", found, err, f.s.asks.refused)
		}
		if edits := f.agentEdits(machineChanA, post.ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want none", edits)
		}
	})
	t.Run("a prune within the day does not try a refused expired edit again", func(t *testing.T) {
		f, h, post := askLeftTheRead(t)
		// A done record that ends an hour after the refusal runs the prune
		// again then.
		other, err := format.NewMessageID(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		done := filepath.Join(f.s.askDir("alpha"), "done")
		if err := os.MkdirAll(done, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := f.s.writeAskPostState(done, other, askPost{Created: time.Now().Add(askRetention + 2*time.Hour).UTC().Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
		f.relay.RejectKind.Store(40003)
		f.s.askTick(time.Now().Add(2*askRetention + time.Hour))
		askRecordOpen(t, f, h.ID)
		f.s.askTick(time.Now().Add(2*askRetention + 3*time.Hour))
		if _, err := os.Stat(filepath.Join(done, other+".json")); !os.IsNotExist(err) {
			t.Fatalf("done record: err %v, want it pruned by the second prune", err)
		}
		askRecordOpen(t, f, h.ID)
		if edits := f.agentEdits(machineChanA, post.ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want none", edits)
		}
	})
	t.Run("an expired edit refused once lands at the next daily prune", func(t *testing.T) {
		f, h, post := askLeftTheRead(t)
		prune := askRefusedPrune(t, f, h)
		f.relay.RejectKind.Store(0)
		// The refused edit is not tried again before the next daily prune.
		f.s.askTick(prune.Add(time.Hour))
		if edits := f.agentEdits(machineChanA, post.ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want none before the next prune", edits)
		}
		f.s.askTick(prune.Add(24 * time.Hour))
		edits := f.agentEdits(machineChanA, post.ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Expired") {
			t.Fatalf("edits = %+v, want the post expired", edits)
		}
		if _, found, err := readAskPost(f.s.askDir("alpha"), h.ID); found || err != nil {
			t.Fatalf("record found %v, err %v; want it pruned", found, err)
		}
	})
	t.Run("a request in a root that cannot be read keeps its post open", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		dir := fsq.AgentInboxNew(root, thread.HumanHandle)
		askUnreadable(t, dir)
		f.s.askTick(askStill())
		if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want the post left open", edits)
		}
		askRecordOpen(t, f, h.ID)
	})
	t.Run("a post closes after its root could not be read at the prune", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		dir := fsq.AgentInboxNew(root, thread.HumanHandle)
		askUnreadable(t, dir)
		later := time.Now().Add(16 * 24 * time.Hour)
		f.s.askTick(later)
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		askOwnerAnswers(t, root, h)
		f.s.askTick(later.Add(time.Minute))
		edits := f.agentEdits(machineChanA, posts[0].ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Answered") {
			t.Fatalf("edits = %+v, want the post answered", edits)
		}
	})
	t.Run("a missing request whose root is not in the read keeps its post open", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		route, _ := f.s.channelRoute(machineChanA)
		rec := askRecordOpen(t, f, h.ID)
		rec.Root = t.TempDir()
		if err := f.s.writeAskPostState(f.s.askDir(route.Name), h.ID, rec); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), h.ID+".md")); err != nil {
			t.Fatal(err)
		}
		f.s.askTick(askStill())
		if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want the post left open", edits)
		}
		askRecordOpen(t, f, h.ID)
	})
	t.Run("a request whose earlier message cannot be dated keeps its post open", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		earlier := format.Header{Schema: format.CurrentSchema, From: h.From, To: []string{thread.HumanHandle}, Thread: h.Thread,
			Kind: format.KindStatus, Subject: "Status", Created: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}
		var err error
		if earlier.ID, err = format.NewMessageID(time.Now().Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		rewriteDecisionOpener(t, root, earlier)
		h.Refs = []string{earlier.ID}
		rewriteDecisionOpener(t, root, h)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		earlier.Created = "not a time"
		data, err := (format.Message{Header: earlier, Body: "x"}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fsq.WriteFileAtomicFollowLinks(fsq.AgentInboxNew(root, thread.HumanHandle), earlier.ID+".md", data, 0o600); err != nil {
			t.Fatal(err)
		}
		f.s.askTick(askStill())
		if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want the post left open", edits)
		}
		askRecordOpen(t, f, h.ID)
	})
	t.Run("a seat that connects while mail arrives keeps its post open", func(t *testing.T) {
		f := standalone(t)
		base := filepath.Join(canonicalTempDir(t), ".agent-mail")
		claude := liveSessionAt(t, "claude", filepath.Join(base, "s1"))
		codex := askSeatAs(t, "codex", filepath.Join(base, "s2"), "codex")
		activeChannel(t, f.s, claude, machineChanA)
		activeChannel(t, f.s, codex, machineChanB)
		f.groupState(t, machineChanA)
		f.groupState(t, machineChanB)
		askQuestionTo(t, codex, codex.Root, nil)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanB)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		askDisconnect(t, f, "codex")
		f.s.askTick(askStill())
		activeChannel(t, f.s, codex, machineChanB)
		askMailTo(t, claude)
		f.s.askTick(time.Now())
		if edits := f.agentEdits(machineChanB, posts[0].ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want the post left open", edits)
		}
	})
	t.Run("a request in another session keeps its post open while that session cannot be read", func(t *testing.T) {
		f := standalone(t)
		base := filepath.Join(canonicalTempDir(t), ".agent-mail")
		b := liveSessionAt(t, "alpha", filepath.Join(base, "s1"))
		activeChannel(t, f.s, b, machineChanA)
		f.groupState(t, machineChanA)
		other := filepath.Join(base, "s2")
		askQuestionTo(t, b, other, decisionContext())
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		dir := fsq.AgentInboxNew(other, thread.HumanHandle)
		askUnreadable(t, dir)
		f.s.askTick(askStill())
		startAskOwner(t, f)
		replyToDecisionPost(t, f, posts[0], "ship", time.Now())
		if acks := f.agentMessages(machineChanA); len(acks) != 2 || !strings.Contains(acks[1].Content, "unreadable") {
			t.Fatalf("acks = %+v, want the unreadable refusal", acks[1:])
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		f.s.askTick(askStill().Add(sessionViewReconcile))
		if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want the post left open", edits)
		}
	})
	t.Run("a stored root spelled another way keeps the post open while its session cannot be read", func(t *testing.T) {
		f := standalone(t)
		base := filepath.Join(canonicalTempDir(t), ".agent-mail")
		b := liveSessionAt(t, "alpha", filepath.Join(base, "s1"))
		activeChannel(t, f.s, b, machineChanA)
		f.groupState(t, machineChanA)
		other := filepath.Join(base, "s2")
		h := askQuestionTo(t, b, other, nil)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		// A root kept by an earlier read can be spelled another way than
		// the current read spells it.
		rec := askRecordOpen(t, f, h.ID)
		for i, root := range rec.CopyRoots {
			rec.CopyRoots[i] = root + string(filepath.Separator)
		}
		if err := f.s.writeAskPostState(f.s.askDir("alpha"), h.ID, rec); err != nil {
			t.Fatal(err)
		}
		askUnreadable(t, fsq.AgentInboxNew(other, thread.HumanHandle))
		f.s.askTick(askStill())
		if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want the post left open", edits)
		}
	})
	t.Run("a request in another session keeps its record at the prune while that session cannot be read", func(t *testing.T) {
		f := standalone(t)
		base := filepath.Join(canonicalTempDir(t), ".agent-mail")
		b := liveSessionAt(t, "alpha", filepath.Join(base, "s1"))
		activeChannel(t, f.s, b, machineChanA)
		f.groupState(t, machineChanA)
		other := filepath.Join(base, "s2")
		h := askQuestionTo(t, b, other, nil)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		dir := fsq.AgentInboxNew(other, thread.HumanHandle)
		askUnreadable(t, dir)
		later := time.Now().Add(16 * 24 * time.Hour)
		f.s.askTick(later)
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		askOwnerAnswers(t, b.Root, h)
		f.s.askTick(later.Add(time.Minute))
		edits := f.agentEdits(machineChanA, posts[0].ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Answered") {
			t.Fatalf("edits = %+v, want the post answered", edits)
		}
	})
	t.Run("a missing request closes its post while a session that does not hold it cannot be read", func(t *testing.T) {
		// The base root holds every session: a session in it that cannot be
		// read still does not hold the request.
		for _, seat := range []string{"s1", ""} {
			f, _, post := askBrokenSession(t, seat)
			startAskOwner(t, f)
			replyToDecisionPost(t, f, post, "ship", time.Now())
			if acks := f.agentMessages(machineChanA); len(acks) != 2 || !strings.Contains(acks[1].Content, "Already answered") {
				t.Fatalf("seat %q: acks = %+v, want the request taken as answered", seat, acks[1:])
			}
			f.s.askTick(askStill())
			edits := f.agentEdits(machineChanA, post.ID)
			if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Expired") {
				t.Fatalf("seat %q: edits = %+v, want the post expired", seat, edits)
			}
		}
	})
	t.Run("an older record without the roots of the request's copies ends its post when the keep runs out", func(t *testing.T) {
		f, h, post := askBrokenSession(t, "s1")
		rec := askRecordOpen(t, f, h.ID)
		rec.CopyRoots = nil
		if err := f.s.writeAskPostState(f.s.askDir("alpha"), h.ID, rec); err != nil {
			t.Fatal(err)
		}
		// Any skipped root may hold the request of such a record.
		f.s.askTick(askStill())
		f.s.askTick(time.Now().Add(16 * 24 * time.Hour))
		if edits := f.agentEdits(machineChanA, post.ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want the post left open", edits)
		}
		f.s.askTick(time.Now().Add(2*askRetention + time.Hour))
		edits := f.agentEdits(machineChanA, post.ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Expired") {
			t.Fatalf("edits = %+v, want the post expired", edits)
		}
	})
	t.Run("a post whose root stays unreadable ends as expired 30 days after the request", func(t *testing.T) {
		f, root, _ := sessionQuestion(t)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		dir := fsq.AgentInboxNew(root, thread.HumanHandle)
		askUnreadable(t, dir)
		f.s.askTick(time.Now().Add(29 * 24 * time.Hour))
		if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want the post left open", edits)
		}
		f.s.askTick(time.Now().Add(30*24*time.Hour + time.Hour))
		edits := f.agentEdits(machineChanA, posts[0].ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Expired") {
			t.Fatalf("edits = %+v, want the post expired", edits)
		}
	})
	t.Run("a phone answer closes the post after the seat moved to another session", func(t *testing.T) {
		f, b := askDecisionInSession(t)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		activeChannel(t, f.s, liveSessionAt(t, "alpha", filepath.Join(filepath.Dir(b.Root), "s2")), machineChanA)
		f.s.askTick(askStill())
		startAskOwner(t, f)
		replyToDecisionPost(t, f, posts[0], "ship", time.Now())
		if ids := inboxPrompts(t, b.Root); len(ids) != 1 {
			t.Fatalf("answers = %v, want one", ids)
		}
		f.s.askTick(askStill().Add(time.Second))
		edits := f.agentEdits(machineChanA, posts[0].ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Answered (Buzz)") {
			t.Fatalf("edits = %+v, want the post answered", edits)
		}
	})
	t.Run("a closing edit refused once lands when the relay accepts again", func(t *testing.T) {
		f, later, h := askAnsweredLate(t)
		if p := f.s.askTick(later.Add(time.Minute)); p.next.Before(later.Add(2 * time.Minute)) {
			t.Fatalf("next step at %v, want none for a minute", p.next)
		}
		askRecordOpen(t, f, h.ID)
		f.relay.RejectKind.Store(0)
		// The refused edit waits for the next daily prune.
		post := f.agentMessages(machineChanA)[0]
		f.s.askTick(later.Add(time.Hour))
		if edits := f.agentEdits(machineChanA, post.ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want none before the next prune", edits)
		}
		f.s.askTick(later.Add(time.Minute + 24*time.Hour))
		edits := f.agentEdits(machineChanA, post.ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Answered") {
			t.Fatalf("edits = %+v, want the post answered", edits)
		}
	})
	t.Run("a refused closing edit never drops a record whose date cannot be read", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		f.s.askTick(time.Now())
		rec := askRecordOpen(t, f, h.ID)
		rec.Created = "not a date"
		if err := f.s.writeAskPostState(f.s.askDir("alpha"), h.ID, rec); err != nil {
			t.Fatal(err)
		}
		askOwnerAnswers(t, root, h)
		f.relay.RejectKind.Store(40003)
		f.s.askTick(askStill())
		askRecordOpen(t, f, h.ID)
		f.s.askTick(time.Now().Add(25 * time.Hour))
		askRecordOpen(t, f, h.ID)
		// The prune removes it 15 days after its file was last written.
		f.s.askTick(time.Now().Add(askRetention + time.Hour))
		if _, found, err := readAskPost(f.s.askDir("alpha"), h.ID); found || err != nil {
			t.Fatalf("record found %v, err %v; want it pruned", found, err)
		}
	})
	t.Run("a closing edit that the relay refuses for a day lets the record go after 15 days", func(t *testing.T) {
		f, later, h := askAnsweredLate(t)
		f.s.askTick(later.Add(time.Minute))
		askRecordOpen(t, f, h.ID)
		logs := captureStderr(t, func() { f.s.askTick(later.Add(time.Minute + 24*time.Hour)) })
		if !strings.Contains(logs, "the relay refused its closing edit twice") {
			t.Fatalf("logs = %q, want the open post logged", logs)
		}
		if _, found, err := readAskPost(f.s.askDir("alpha"), h.ID); found || err != nil || len(f.s.asks.refused) != 0 {
			t.Fatalf("record found %v, err %v, refusals %v; want it gone", found, err, f.s.asks.refused)
		}
	})
	t.Run("a post closes at the prune after its seat name moves to another handle", func(t *testing.T) {
		f := standalone(t)
		s1 := filepath.Join(canonicalTempDir(t), ".agent-mail", "s1")
		alpha := liveSessionAt(t, "alpha", s1)
		activeChannel(t, f.s, alpha, machineChanA)
		f.groupState(t, machineChanA)
		askQuestionTo(t, alpha, s1, nil)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		// Another seat keeps the old handle, and alpha's name moves to a new one.
		activeChannel(t, f.s, liveSessionAt(t, "beta", s1), machineChanB)
		f.groupState(t, machineChanB)
		activeChannel(t, f.s, askSeatAs(t, "alpha", s1, "other"), machineChanA)
		f.s.askTick(askStill())
		f.s.askTick(time.Now().Add(thread.DefaultObligationMaxAge + 25*time.Hour))
		edits := f.agentEdits(machineChanA, posts[0].ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Expired") {
			t.Fatalf("edits = %+v, want the post expired at the prune", edits)
		}
	})
	t.Run("a request in a reference loop closes its post", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		id, err := format.NewMessageID(time.Now().Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		rewriteDecisionOpener(t, root, format.Header{Schema: format.CurrentSchema, ID: id, From: h.From, To: []string{thread.HumanHandle},
			Thread: h.Thread, Kind: format.KindStatus, Subject: "Status", Refs: []string{h.ID}, Created: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)})
		h.Refs = []string{id}
		rewriteDecisionOpener(t, root, h)
		f.s.askTick(askStill())
		edits := f.agentEdits(machineChanA, posts[0].ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Expired") {
			t.Fatalf("edits = %+v, want the post closed", edits)
		}
	})
	t.Run("a post kept open for a removed session expires at the prune", func(t *testing.T) {
		f, h, post := askRemovedSession(t)
		live, prune := f.s.posts, time.Now().Add(thread.DefaultObligationMaxAge+25*time.Hour)
		// An edit that is backing off waits.
		calls := 0
		f.s.asks.edits = map[string]mirrorBackoff{filepath.Join(f.s.askDir("alpha"), h.ID+".json"): {until: prune.Add(time.Minute)}}
		f.s.posts = failedEdits{live, buzzop.NotSent, &calls}
		f.s.askTick(prune)
		if calls != 0 {
			t.Fatalf("edits sent = %d during the backoff, want none", calls)
		}
		// An edit with an unknown result, or not sent, keeps the record. A
		// relay that stays down logs once.
		var logs string
		for i, out := range []buzzop.Outcome{buzzop.Unknown, buzzop.NotSent, buzzop.NotSent} {
			f.s.posts = failedEdits{live, out, &calls}
			logs += captureStderr(t, func() { f.s.askTick(prune.Add(time.Duration(i+1) * dialogEditBackoffMax)) })
			askRecordOpen(t, f, h.ID)
		}
		if n := strings.Count(logs, "keeps waiting for its expired edit"); n != 1 {
			t.Fatalf("log lines = %d, want one:\n%s", n, logs)
		}
		f.s.posts = live
		f.s.askTick(prune.Add(4 * dialogEditBackoffMax))
		edits := f.agentEdits(machineChanA, post.ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Expired") {
			t.Fatalf("edits = %+v, want the post expired at the prune", edits)
		}
		if _, found, err := readAskPost(f.s.askDir("alpha"), h.ID); found || err != nil {
			t.Fatalf("record found %v, err %v; want it pruned", found, err)
		}
	})
	t.Run("the prune edit does not hold the asks lock", func(t *testing.T) {
		f, h, _ := askRemovedSession(t)
		hang := hangingEdits{f.s.posts, make(chan struct{}), make(chan struct{})}
		f.s.posts = hang
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.s.askTick(time.Now().Add(thread.DefaultObligationMaxAge + 25*time.Hour))
		}()
		<-hang.entered
		locked := make(chan struct{})
		go func() {
			f.s.asks.mu.Lock()
			close(locked)
			f.s.asks.mu.Unlock()
		}()
		select {
		case <-locked:
		case <-time.After(100 * time.Millisecond):
			t.Error("a pick waits for the asks lock during the prune edit")
		}
		close(hang.release)
		<-done
		<-locked
		askRecordOpen(t, f, h.ID)
	})
	t.Run("a missing request closes its post while another file cannot be read", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		askStray(t, root)
		if err := os.Remove(filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), h.ID+".md")); err != nil {
			t.Fatal(err)
		}
		f.s.askTick(askStill())
		edits := f.agentEdits(machineChanA, posts[0].ID)
		if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Expired") {
			t.Fatalf("edits = %+v, want the post closed", edits)
		}
	})
	t.Run("a decision block that is not valid shows no options and no door", func(t *testing.T) {
		f, root, h := sessionDecisionQuestion(t)
		// A task reference holds no white space.
		h.Context[format.TaskRefKey] = "task 7"
		rewriteDecisionOpener(t, root, h)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 || strings.Contains(posts[0].Content, "Options:") || strings.Contains(posts[0].Content, oneWayMark) {
			t.Fatalf("posts = %+v, want one post without options or the door mark", posts)
		}
		if record := askRecordOpen(t, f, h.ID); record.Decision != nil {
			t.Fatalf("record decision = %+v, want none", record.Decision)
		}
	})
}

// A pick on the phone is delivered for every request whose post the phone
// keeps open: it reads the request as the post does.
func TestAskDecisionPickFollowsThePost(t *testing.T) {
	t.Run("a pick on a request in another session is delivered", func(t *testing.T) {
		f := standalone(t)
		base := filepath.Join(canonicalTempDir(t), ".agent-mail")
		b := liveSessionAt(t, "alpha", filepath.Join(base, "s1"))
		activeChannel(t, f.s, b, machineChanA)
		f.groupState(t, machineChanA)
		askQuestionTo(t, b, filepath.Join(base, "s2"), decisionContext())
		f.s.askTick(time.Now())
		askPickDelivered(t, f, b.Root)
	})
	t.Run("a pick is delivered while a file in another session cannot be read", func(t *testing.T) {
		f, b := askDecisionInSession(t)
		askStray(t, filepath.Join(filepath.Dir(b.Root), "s2"))
		f.s.askTick(time.Now())
		askPickDelivered(t, f, b.Root)
	})
	t.Run("a pick is refused while a file in its own session cannot be read", func(t *testing.T) {
		f, b := askDecisionInSession(t)
		askStray(t, b.Root)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		startAskOwner(t, f)
		replyToDecisionPost(t, f, posts[0], "ship", time.Now())
		if ids := inboxPrompts(t, b.Root); len(ids) != 0 {
			t.Fatalf("answers = %v, want none", ids)
		}
		if acks := f.agentMessages(machineChanA); len(acks) != 2 || !strings.Contains(acks[1].Content, "unreadable") {
			t.Fatalf("acks = %+v, want the refusal", acks[1:])
		}
	})
	t.Run("a pick is refused while an earlier message in another session cannot be dated", func(t *testing.T) {
		f := standalone(t)
		b := liveSessionAt(t, "alpha", filepath.Join(canonicalTempDir(t), ".agent-mail", "s1"))
		activeChannel(t, f.s, b, machineChanA)
		f.groupState(t, machineChanA)
		other := filepath.Join(filepath.Dir(b.Root), "s2")
		earlier := format.Header{Schema: format.CurrentSchema, From: b.Handle, To: []string{thread.HumanHandle}, Thread: "p2p/agent__user",
			Kind: format.KindStatus, Subject: "Status", Created: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}
		var err error
		if earlier.ID, err = format.NewMessageID(time.Now().Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		writeAskMsg(t, other, thread.HumanHandle, earlier.ID, earlier)
		h := askQuestionTo(t, b, b.Root, decisionContext())
		h.Refs = []string{earlier.ID}
		writeAskMsg(t, b.Root, thread.HumanHandle, h.ID, h)
		writeAskSent(t, b.Root, b.Handle, h)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		if len(posts) != 1 {
			t.Fatalf("posts = %d, want one", len(posts))
		}
		earlier.Created = "not a time"
		writeAskMsg(t, other, thread.HumanHandle, earlier.ID, earlier)
		startAskOwner(t, f)
		replyToDecisionPost(t, f, posts[0], "ship", time.Now())
		if ids := inboxPrompts(t, b.Root); len(ids) != 0 {
			t.Fatalf("answers = %v, want none", ids)
		}
		if acks := f.agentMessages(machineChanA); len(acks) != 2 || !strings.Contains(acks[1].Content, "unreadable") {
			t.Fatalf("acks = %+v, want the refusal", acks[1:])
		}
	})
	t.Run("a pick on a follow-up whose earlier message is missing is delivered", func(t *testing.T) {
		f, root, h := sessionDecisionQuestion(t)
		missing, err := format.NewMessageID(time.Now().Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		h.Refs = []string{missing}
		rewriteDecisionOpener(t, root, h)
		f.s.askTick(time.Now())
		askPickDelivered(t, f, root)
	})
	t.Run("a pick is refused while the prune expires its post", func(t *testing.T) {
		f, root, _ := sessionDecisionQuestion(t)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		live, prune := f.s.posts, time.Now().Add(thread.DefaultObligationMaxAge+25*time.Hour)
		hang := hangingEdits{live, make(chan struct{}), make(chan struct{})}
		f.s.posts = hang
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.s.pruneAsks(prune, nil)
		}()
		<-hang.entered
		startAskOwner(t, f)
		replyToDecisionPost(t, f, posts[0], "ship", time.Now())
		close(hang.release)
		<-done
		f.s.posts = live
		f.s.pruneAsks(prune.Add(dialogEditBackoffMax), nil)
		if ids := inboxPrompts(t, root); len(ids) != 0 {
			t.Fatalf("answers = %v, want none for a post that expired", ids)
		}
		if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "→ Expired") {
			t.Fatalf("edits = %+v, want the post expired", edits)
		}
	})
	t.Run("the prune does not expire the post of a delivered answer", func(t *testing.T) {
		f, root, _ := sessionDecisionQuestion(t)
		f.s.askTick(time.Now())
		posts := f.agentMessages(machineChanA)
		askPickDelivered(t, f, root)
		f.s.pruneAsks(time.Now().Add(thread.DefaultObligationMaxAge+25*time.Hour), nil)
		if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 0 {
			t.Fatalf("edits = %+v, want none over the delivered answer", edits)
		}
	})
	t.Run("a pick is refused only for an ambiguous message that names its request", func(t *testing.T) {
		f, b := askDecisionInSession(t)
		// Two older requests in the same thread, and an owner reply that could
		// close either one.
		for i, ctx := range []map[string]any{decisionContext(), nil} {
			at := time.Now().Add(time.Duration(i-3) * time.Hour)
			id, err := format.NewMessageID(at)
			if err != nil {
				t.Fatal(err)
			}
			writeAskMsg(t, b.Root, thread.HumanHandle, id, format.Header{Schema: format.CurrentSchema, ID: id, From: b.Handle, To: []string{thread.HumanHandle},
				Thread: "p2p/agent__user", Kind: format.KindQuestion, Subject: "Old question", Context: ctx, Created: at.UTC().Format(time.RFC3339Nano)})
		}
		at := time.Now().Add(-time.Hour)
		id, err := format.NewMessageID(at)
		if err != nil {
			t.Fatal(err)
		}
		writeAskSent(t, b.Root, thread.HumanHandle, format.Header{Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle, To: []string{b.Handle},
			Thread: "p2p/agent__user", Kind: format.KindAnswer, Subject: "Re: Old question", Created: at.UTC().Format(time.RFC3339Nano)})
		f.s.askTick(time.Now())
		var newer, old nostr.Event
		for _, post := range f.agentMessages(machineChanA) {
			if strings.Contains(post.Content, "When do we ship?") {
				newer = post
			} else if strings.Contains(post.Content, "Old question") && strings.Contains(post.Content, "Ship") {
				old = post
			}
		}
		if newer.Content == "" || old.Content == "" {
			t.Fatalf("posts = %+v, want both decision requests", f.agentMessages(machineChanA))
		}
		startAskOwner(t, f)
		replyToDecisionPost(t, f, old, "ship", time.Now())
		replyToDecisionPost(t, f, newer, "ship", time.Now())
		if ids := inboxPrompts(t, b.Root); len(ids) != 1 {
			t.Fatalf("answers = %v, want one for the newer request", ids)
		}
		acks := f.agentMessages(machineChanA)
		if refused := acks[len(acks)-2]; !strings.Contains(refused.Content, "unreadable") {
			t.Fatalf("ack = %q, want the older request refused", refused.Content)
		}
	})
	t.Run("a pick from a seat in the base root is delivered while a file in a session cannot be read", func(t *testing.T) {
		f := standalone(t)
		base := filepath.Join(canonicalTempDir(t), ".agent-mail")
		b := liveSessionAt(t, "alpha", base)
		activeChannel(t, f.s, b, machineChanA)
		f.groupState(t, machineChanA)
		askQuestionTo(t, b, b.Root, decisionContext())
		session := filepath.Join(base, "s1")
		if err := fsq.EnsureAgentDirs(session, "agent"); err != nil {
			t.Fatal(err)
		}
		askStray(t, session)
		f.s.askTick(time.Now())
		askPickDelivered(t, f, b.Root)
	})
	t.Run("a pick on a request older than 14 days is delivered", func(t *testing.T) {
		f, root, h := sessionDecisionQuestion(t)
		if err := os.Remove(filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), h.ID+".md")); err != nil {
			t.Fatal(err)
		}
		asked := time.Now().Add(-thread.DefaultObligationMaxAge - 24*time.Hour)
		id, err := format.NewMessageID(asked)
		if err != nil {
			t.Fatal(err)
		}
		h.ID, h.Created, h.ReplyBy = id, asked.UTC().Format(time.RFC3339Nano), asked.Add(time.Hour).Format(time.RFC3339)
		rewriteDecisionOpener(t, root, h)
		// The phone posted it when it was new.
		f.s.askTick(asked.Add(time.Minute))
		askPickDelivered(t, f, root)
	})
}

// askDecisionInSession connects a seat in session s1 of a project and writes
// its decision request to the owner there.
func askDecisionInSession(t *testing.T) (*standaloneFixture, binding.Binding) {
	t.Helper()
	f := standalone(t)
	b := liveSessionAt(t, "alpha", filepath.Join(canonicalTempDir(t), ".agent-mail", "s1"))
	activeChannel(t, f.s, b, machineChanA)
	f.groupState(t, machineChanA)
	askQuestionTo(t, b, b.Root, decisionContext())
	return f, b
}

// askPickDelivered picks Ship on the one post and fails unless the answer
// reached the seat's inbox in root.
func askPickDelivered(t *testing.T, f *standaloneFixture, root string) {
	t.Helper()
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want one", len(posts))
	}
	startAskOwner(t, f)
	replyToDecisionPost(t, f, posts[0], "ship", time.Now())
	ids := inboxPrompts(t, root)
	if len(ids) != 1 {
		t.Fatalf("answers = %v, want one; acks = %+v", ids, f.agentMessages(machineChanA)[1:])
	}
	answer, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "agent"), ids[0]+".md"))
	if err != nil || answer.Body != "Ship\n" {
		t.Fatalf("answer = %q, %v; want Ship", answer.Body, err)
	}
}

// The mail is read again only once a changed mail folder is still, at most
// every 2 s while it keeps changing, or a minute after a read that skipped a
// file. A step between those uses the last read. AMQ never rewrites a
// message in place, so a rewrite in place changes no folder, and only a full
// read can see it.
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
		reads := f.s.asks.reads
		h.To = []string{"other"}
		rewriteDecisionOpener(t, root, h)
		down.Store(false)
		f.s.askTick(time.Now())
		if posts := f.agentMessages(machineChanA); len(posts) != 1 || f.s.asks.reads != reads {
			t.Fatalf("posts = %d after %d more reads, want the post from the last read", len(posts), f.s.asks.reads-reads)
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
	t.Run("a session whose owner folder cannot be read is read again a minute later", func(t *testing.T) {
		f := standalone(t)
		base := filepath.Join(canonicalTempDir(t), ".agent-mail")
		b := liveSessionAt(t, "alpha", filepath.Join(base, "s1"))
		activeChannel(t, f.s, b, machineChanA)
		f.groupState(t, machineChanA)
		user := filepath.Join(base, "s2", "agents", thread.HumanHandle)
		if err := fsq.EnsureAgentDirs(filepath.Dir(filepath.Dir(user)), thread.HumanHandle); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(user, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(user, 0o700) })
		now := askStill()
		f.s.askTick(now)
		reads := f.s.asks.reads
		for _, step := range []time.Duration{5, 10, 20, 30, 50} {
			f.s.askTick(now.Add(step * time.Second))
		}
		if f.s.asks.reads != reads {
			t.Fatalf("reads = %d before the minute, want %d", f.s.asks.reads, reads)
		}
		f.s.askTick(now.Add(sessionViewReconcile + time.Second))
		if f.s.asks.reads != reads+1 {
			t.Fatalf("reads = %d after the minute, want %d", f.s.asks.reads, reads+1)
		}
	})
	t.Run("a change is read once its folder is still", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		f.s.askTick(time.Now())
		reads := f.s.asks.reads
		askSecondQuestion(t, root, h)
		f.s.askTick(time.Now())
		if posts := f.agentMessages(machineChanA); len(posts) != 1 || f.s.asks.reads != reads {
			t.Fatalf("posts = %d after %d reads while the folder changes, want no read yet", len(posts), f.s.asks.reads-reads)
		}
		f.s.askTick(askStill())
		f.s.askTick(askStill().Add(machineScanInterval))
		if posts := f.agentMessages(machineChanA); len(posts) != 2 || f.s.asks.reads != reads+1 {
			t.Fatalf("posts = %d after %d reads once the folder is still, want the second request from one read", len(posts), f.s.asks.reads-reads)
		}
	})
	t.Run("a second read opens only the new file", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		// The first read keeps the header of each file that is still.
		time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
		f.s.askTick(time.Now())
		opened := f.s.asks.opened
		askSecondQuestion(t, root, h)
		f.s.askTick(askStill())
		if posts := f.agentMessages(machineChanA); len(posts) != 2 || f.s.asks.opened != opened+1 {
			t.Fatalf("posts = %d after %d files opened, want the second request from the new file only", len(posts), f.s.asks.opened-opened)
		}
	})
	t.Run("a folder that keeps changing is read every 2 s", func(t *testing.T) {
		f, root, h := sessionQuestion(t)
		f.s.askTick(time.Now())
		askSecondQuestion(t, root, h)
		// The folder's change time stays ahead of every step below, as when
		// it keeps changing.
		start := time.Now()
		ahead := start.Add(time.Hour)
		if err := os.Chtimes(fsq.AgentInboxNew(root, thread.HumanHandle), ahead, ahead); err != nil {
			t.Fatal(err)
		}
		reads := f.s.asks.reads
		for _, at := range []time.Duration{0, machineScanInterval - 100*time.Millisecond} {
			f.s.askTick(start.Add(at))
			if posts := f.agentMessages(machineChanA); len(posts) != 1 || f.s.asks.reads != reads {
				t.Fatalf("posts = %d after %d reads %s into the change, want no read yet", len(posts), f.s.asks.reads-reads, at)
			}
		}
		f.s.askTick(start.Add(machineScanInterval))
		if posts := f.agentMessages(machineChanA); len(posts) != 2 || f.s.asks.reads != reads+1 {
			t.Fatalf("posts = %d after %d reads in 2 s of change, want one read", len(posts), f.s.asks.reads-reads)
		}
	})
}

// askStill is a time at which every folder written so far is still.
func askStill() time.Time { return time.Now().Add(fsq.FileVersionSettle + 100*time.Millisecond) }

// askSecondQuestion writes a second question like h to the owner in root.
func askSecondQuestion(t *testing.T, root string, h format.Header) {
	t.Helper()
	id, err := format.NewMessageID(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h.ID, h.Subject = id, "And the docs?"
	rewriteDecisionOpener(t, root, h)
}

// askQuestionTo writes a question from b's handle to the owner in the
// session at other, as amq send --session does: the owner's copy lands in
// other, and the sender's copy stays in b's root.
func askQuestionTo(t *testing.T, b binding.Binding, other string, context map[string]any) format.Header {
	t.Helper()
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	h := format.Header{Schema: format.CurrentSchema, ID: id, From: b.Handle, To: []string{thread.HumanHandle},
		Thread: "p2p/agent__user", Kind: format.KindQuestion, Subject: "When do we ship?", Context: context,
		ReplyTo: b.Handle + "@" + filepath.Base(b.Root), Created: now.UTC().Format(time.RFC3339Nano)}
	writeAskMsg(t, other, thread.HumanHandle, id, h)
	writeAskSent(t, b.Root, b.Handle, h)
	// The chat reply that settles the request goes to b's handle in other.
	if err := fsq.EnsureAgentDirs(other, b.Handle); err != nil {
		t.Fatal(err)
	}
	return h
}

// writeAskSent writes h as the sender's copy in agent's outbox in root.
func writeAskSent(t *testing.T, root, agent string, h format.Header) {
	t.Helper()
	raw, err := (format.Message{Header: h, Body: "x"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, agent), h.ID+".md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// askStray writes a file that cannot be read as a message into the owner's
// inbox in root.
func askStray(t *testing.T, root string) {
	t.Helper()
	if err := fsq.EnsureAgentDirs(root, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxCur(root, thread.HumanHandle), "stray.md"), []byte("not a message\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// askBrokenSession posts a request of a seat in the session folder seat of
// the base root ("" for the base root itself) and then removes it, while the
// owner's inbox in session s3 cannot be read.
func askBrokenSession(t *testing.T, seat string) (*standaloneFixture, format.Header, nostr.Event) {
	t.Helper()
	f := standalone(t)
	base := filepath.Join(canonicalTempDir(t), ".agent-mail")
	b := liveSessionAt(t, "alpha", filepath.Join(base, seat))
	activeChannel(t, f.s, b, machineChanA)
	f.groupState(t, machineChanA)
	h := askQuestionTo(t, b, b.Root, decisionContext())
	broken := filepath.Join(base, "s3")
	if err := fsq.EnsureAgentDirs(broken, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	askUnreadable(t, fsq.AgentInboxNew(broken, thread.HumanHandle))
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want one", len(posts))
	}
	for _, dir := range []string{fsq.AgentInboxNew(b.Root, thread.HumanHandle), fsq.AgentOutboxSent(b.Root, b.Handle)} {
		if err := os.Remove(filepath.Join(dir, h.ID+".md")); err != nil {
			t.Fatal(err)
		}
	}
	return f, h, posts[0]
}

// askOwnerAnswers writes the owner's answer to h into root.
func askOwnerAnswers(t *testing.T, root string, h format.Header) {
	t.Helper()
	id, err := format.NewMessageID(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := publishPromptAt(root, id, time.Now(), mailprompt.Prompt{To: h.From, From: thread.HumanHandle,
		Thread: h.Thread, Subject: "Re: " + h.Subject, Kind: format.KindAnswer, Refs: []string{h.ID}, Body: "Ship it."}); err != nil {
		t.Fatal(err)
	}
}

// askUnreadable makes dir unreadable until the test ends.
func askUnreadable(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

// askLeftTheRead posts a request whose file then cannot be read. The prune
// keeps its record 16 days later.
func askLeftTheRead(t *testing.T) (*standaloneFixture, format.Header, nostr.Event) {
	t.Helper()
	f, root, h := sessionQuestion(t)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want one", len(posts))
	}
	dir := fsq.AgentInboxNew(root, thread.HumanHandle)
	if _, err := fsq.WriteFileAtomicFollowLinks(dir, h.ID+".md", []byte("not a message\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.s.askTick(askStill())
	f.s.askTick(time.Now().Add(askRetention + time.Hour))
	askRecordOpen(t, f, h.ID)
	return f, h, posts[0]
}

// askRefusedPrune runs the prune 30 days after request h while the relay
// refuses edits. The record stays, and the refusal does not move the next
// prune closer than a day.
func askRefusedPrune(t *testing.T, f *standaloneFixture, h format.Header) time.Time {
	t.Helper()
	f.relay.RejectKind.Store(40003)
	prune := time.Now().Add(2*askRetention + time.Hour)
	f.s.askTick(prune)
	askRecordOpen(t, f, h.ID)
	if f.s.asks.pruneAt.Before(prune.Add(24 * time.Hour)) {
		t.Fatalf("next prune at %v, want a day after %v", f.s.asks.pruneAt, prune)
	}
	return prune
}

// askAnsweredLate posts a request, and the owner answers it 16 days later
// while the relay refuses edits.
func askAnsweredLate(t *testing.T) (*standaloneFixture, time.Time, format.Header) {
	t.Helper()
	f, root, h := sessionQuestion(t)
	f.s.askTick(time.Now())
	if posts := f.agentMessages(machineChanA); len(posts) != 1 {
		t.Fatalf("posts = %d, want one", len(posts))
	}
	later := time.Now().Add(16 * 24 * time.Hour)
	f.s.askTick(later)
	askOwnerAnswers(t, root, h)
	f.relay.RejectKind.Store(40003)
	return f, later, h
}

// askSeatAs binds name to handle in root.
func askSeatAs(t *testing.T, name, root, handle string) binding.Binding {
	t.Helper()
	b := liveSessionAt(t, name, root)
	if err := fsq.EnsureAgentDirs(root, handle); err != nil {
		t.Fatal(err)
	}
	b.Handle = handle
	if err := binding.WriteNamed(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// askDisconnect suspends the channel of seat name, so the phone no longer
// serves it.
func askDisconnect(t *testing.T, f *standaloneFixture, name string) {
	t.Helper()
	r := channelState(t, f.s, name)
	r.Suspended = "test"
	if err := f.s.save(&r, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// askMailTo writes a status from the owner to b's inbox now, so the folder
// changed under a second ago.
func askMailTo(t *testing.T, b binding.Binding) {
	t.Helper()
	id, err := format.NewMessageID(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	writeAskMsg(t, b.Root, b.Handle, id, format.Header{Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle, To: []string{b.Handle},
		Thread: "p2p/agent__user", Kind: format.KindStatus, Subject: "FYI", Created: time.Now().UTC().Format(time.RFC3339Nano)})
}

// askRemovedSession posts a request of a seat in session s1, then moves the
// seat to s2 under the same name and removes s1. The post stays open until
// the prune.
func askRemovedSession(t *testing.T) (*standaloneFixture, format.Header, nostr.Event) {
	t.Helper()
	f := standalone(t)
	base := filepath.Join(canonicalTempDir(t), ".agent-mail")
	b := liveSessionAt(t, "alpha", filepath.Join(base, "s1"))
	activeChannel(t, f.s, b, machineChanA)
	f.groupState(t, machineChanA)
	h := askQuestionTo(t, b, b.Root, nil)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want one", len(posts))
	}
	activeChannel(t, f.s, liveSessionAt(t, "alpha", filepath.Join(base, "s2")), machineChanA)
	if err := os.RemoveAll(b.Root); err != nil {
		t.Fatal(err)
	}
	f.s.askTick(askStill())
	if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 0 {
		t.Fatalf("edits = %+v before the prune, want the post left open", edits)
	}
	return f, h, posts[0]
}

// failedEdits are posts whose edits end with out, counted in calls.
type failedEdits struct {
	posts
	out   buzzop.Outcome
	calls *int
}

func (p failedEdits) Edit(context.Context, buzzop.Key, string, string, string) buzzop.Result {
	*p.calls++
	return buzzop.Result{Outcome: p.out, Reason: "relay down"}
}

// hangingEdits are posts whose edits wait for release, after they signal
// entered, and are then not sent.
type hangingEdits struct {
	posts
	entered, release chan struct{}
}

func (p hangingEdits) Edit(context.Context, buzzop.Key, string, string, string) buzzop.Result {
	p.entered <- struct{}{}
	<-p.release
	return buzzop.Result{Outcome: buzzop.NotSent, Reason: buzzop.ReasonNoConnection}
}

// askRecordOpen fails unless the ask record of id is still open.
func askRecordOpen(t *testing.T, f *standaloneFixture, id string) askPost {
	t.Helper()
	route, ok := f.s.channelRoute(machineChanA)
	if !ok {
		t.Fatal("ask route is missing")
	}
	record, found, err := readAskPost(f.s.askDir(route.Name), id)
	if err != nil || !found {
		t.Fatalf("record %s: found %v, err %v; want it still open", id, found, err)
	}
	return record
}
