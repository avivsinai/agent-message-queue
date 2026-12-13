package machineagent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/remote/mailprompt"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func sessionQuestion(t *testing.T) (*standaloneFixture, string, format.Header) {
	t.Helper()
	f := standalone(t)
	b := liveSession(t, "alpha")
	activeChannel(t, f.s, b, machineChanA)
	f.groupState(t, machineChanA)
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	h := format.Header{Schema: format.CurrentSchema, ID: id, From: b.Handle, To: []string{"user"},
		Thread: "p2p/agent__user", Kind: format.KindQuestion, Subject: "When do we ship?",
		Created: now.UTC().Format(time.RFC3339Nano), ReplyBy: now.Add(time.Hour).Format(time.RFC3339)}
	data, err := (format.Message{Header: h, Body: "Tomorrow?"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(b.Root, "user"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(b.Root, "user"), id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return f, b.Root, h
}

// A connected mailbox posts an owner question once, with its deadline and reply instructions.
func TestAskIsPostedOnce(t *testing.T) {
	f, _, h := sessionQuestion(t)
	sends := 0
	f.postsOffline(&atomic.Bool{}, func() { sends++ })
	f.s.askTick(time.Now())
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if sends != 1 || len(posts) != 1 {
		t.Fatalf("got %d sends and %d posts, want one of each", sends, len(posts))
	}
	deadline, _ := time.Parse(time.RFC3339, h.ReplyBy)
	want := h.Subject + "\n\nTomorrow?\n\nDefault at " + deadline.Local().Format("Mon 2 Jan 15:04 MST") + ".\nReply in this thread to answer."
	if !strings.Contains(posts[0].Content, want) || writeTag(posts[0], "p") != f.s.id.Owner {
		t.Fatalf("question = %q, tags %v", posts[0].Content, posts[0].Tags)
	}
}

// An owner reply in the post's thread closes the original question in AMQ and in Buzz.
func settleSessionQuestionInChat(t *testing.T, root string, h format.Header) {
	t.Helper()
	now := time.Now()
	chatID, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishPromptAt(root, chatID, now, mailprompt.Prompt{To: h.From, From: thread.HumanHandle,
		Thread: "terminal-chat", Subject: "Path", Kind: format.KindStatus, Body: "Use the existing path."}); err != nil {
		t.Fatal(err)
	}
	settlementID, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishPromptAt(root, settlementID, now, mailprompt.Prompt{To: thread.HumanHandle, From: thread.HumanHandle,
		Thread: h.Thread, Subject: "Settled in chat", Kind: format.KindDecision, Labels: []string{thread.SettledThrough},
		Refs: []string{h.ID}, Context: map[string]any{thread.SettledForContextKey: h.From, "settlement_reason": "answered in the terminal", "settled_in_chat": chatID},
		Body: "Owner settled in chat."}); err != nil {
		t.Fatal(err)
	}
}

func TestAskShowsSettledInChat(t *testing.T) {
	f, root, h := sessionQuestion(t)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("got %d posts, want one question", len(posts))
	}
	settleSessionQuestionInChat(t, root, h)
	f.s.askTick(time.Now())
	edits := f.agentEdits(machineChanA, posts[0].ID)
	if len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ settled in chat") {
		t.Fatalf("edited question = %+v", edits)
	}
}

func askInboxIDs(t *testing.T, root, requester string) []string {
	t.Helper()
	var ids []string
	for _, dir := range []string{fsq.AgentInboxNew(root, requester), fsq.AgentInboxCur(root, requester)} {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			ids = append(ids, strings.TrimSuffix(entry.Name(), ".md"))
		}
	}
	slices.Sort(ids)
	return ids
}

func assertOrdinaryOwnerMail(t *testing.T, root, requester string, before []string, body, eventID string) {
	t.Helper()
	after := askInboxIDs(t, root, requester)
	var added []string
	for _, id := range after {
		if !slices.Contains(before, id) {
			added = append(added, id)
		}
	}
	if len(added) != 1 {
		t.Fatalf("new owner mail = %v, before %v, after %v", added, before, after)
	}
	for _, dir := range []string{fsq.AgentInboxNew(root, requester), fsq.AgentInboxCur(root, requester)} {
		path := filepath.Join(dir, added[0]+".md")
		m, err := format.ReadMessageFile(path)
		if err != nil {
			continue
		}
		if m.Header.From != thread.HumanHandle || m.Header.Kind != format.KindStatus || len(m.Header.Refs) != 0 ||
			m.Body != body+"\n" || !slices.Contains(m.Header.Labels, "nostr:"+eventID) {
			t.Fatalf("ordinary owner mail = %+v body=%q", m.Header, m.Body)
		}
		return
	}
	t.Fatalf("new owner mail %s is unreadable", added[0])
}

func TestLateReplyToSettledAskBecomesOrdinaryMail(t *testing.T) {
	f, root, h := sessionQuestion(t)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("got %d posts, want one question", len(posts))
	}
	settleSessionQuestionInChat(t, root, h)
	f.s.askTick(time.Now())
	before := inboxPrompts(t, root)
	quit := make(chan struct{})
	f.s.owners.start(quit)
	t.Cleanup(func() { close(quit); f.s.owners.stop() })
	evt := f.ownerSignedAt(t, machineChanA, "/merge", time.Now(), nostr.Tag{"e", posts[0].ID.Hex(), "", "reply"})
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	assertOrdinaryOwnerMail(t, root, h.From, before, "/merge", evt.ID.Hex())
	if got := f.lastAgentPost(machineChanA); got != "Delivered as an ordinary message; request was already closed." {
		t.Fatalf("acknowledgement = %q", got)
	}
	beforeReplay := inboxPrompts(t, root)
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	if after := inboxPrompts(t, root); !slices.Equal(after, beforeReplay) {
		t.Fatalf("event replay delivered twice: before %v, after %v", beforeReplay, after)
	}
}

func TestReplyBeforeAskTickSeesLiveSettlement(t *testing.T) {
	f, root, h := sessionQuestion(t)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("got %d posts, want one question", len(posts))
	}
	settleSessionQuestionInChat(t, root, h)
	before := inboxPrompts(t, root)
	quit := make(chan struct{})
	f.s.owners.start(quit)
	t.Cleanup(func() { close(quit); f.s.owners.stop() })
	evt := f.ownerSignedAt(t, machineChanA, "raced the next scan", time.Now(), nostr.Tag{"e", posts[0].ID.Hex(), "", "reply"})
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	assertOrdinaryOwnerMail(t, root, h.From, before, "raced the next scan", evt.ID.Hex())
	if got := f.lastAgentPost(machineChanA); got != "Delivered as an ordinary message; request was already closed." {
		t.Fatalf("acknowledgement = %q", got)
	}
}

func TestAskDeliveryAndSettlementOrders(t *testing.T) {
	for _, order := range []string{"answer first", "settlement first"} {
		t.Run(order, func(t *testing.T) {
			_, root, h := sessionQuestion(t)
			a := askReply{post: askPost{Root: root, From: h.From, Thread: h.Thread, Kind: h.Kind, Subject: h.Subject, Created: h.Created},
				id: h.ID, text: "race"}
			if order == "settlement first" {
				settleSessionQuestionInChat(t, root, h)
			}
			text, err := a.deliver()
			if err != nil {
				t.Fatal(err)
			}
			if order == "answer first" {
				settleSessionQuestionInChat(t, root, h)
				if text != "Answered." {
					t.Fatalf("acknowledgement = %q", text)
				}
			} else if text != "Delivered as an ordinary message; request was already closed." {
				t.Fatalf("acknowledgement = %q", text)
			}
			var delivered int
			for _, id := range inboxPrompts(t, root) {
				m, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, h.From), id+".md"))
				if err != nil || m.Body != "race\n" {
					continue
				}
				delivered++
				if order == "settlement first" && len(m.Header.Refs) != 0 {
					t.Fatalf("settlement-first reply is an answer: %+v", m.Header)
				}
				if order == "answer first" && !slices.Equal(m.Header.Refs, []string{h.ID}) {
					t.Fatalf("answer-first reply lost its answer link: %+v", m.Header)
				}
			}
			if delivered != 1 {
				t.Fatalf("owner reply deliveries = %d", delivered)
			}
			_, reduced, err := thread.ScanObligations([]thread.ScanRoot{{Root: root}}, time.Now().Add(-thread.DefaultObligationMaxAge), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, ob := range reduced.Obligations {
				if ob.Opener.ID != h.ID {
					continue
				}
				wantKind := format.KindDecision
				if order == "answer first" {
					wantKind = format.KindAnswer
				}
				if ob.ClosedBy == nil || ob.ClosedBy.Kind != wantKind {
					t.Fatalf("history closer = %+v, want kind %s", ob.ClosedBy, wantKind)
				}
				return
			}
			t.Fatal("question obligation missing")
		})
	}
}

func TestAskDeliveryChecksStateInsideReplyLock(t *testing.T) {
	_, rootPath, h := sessionQuestion(t)
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	file, err := root.OpenLockFile("meta", "reply-"+h.ID+".lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	previous := askDeliveryLockedHook
	askDeliveryLockedHook = func() {
		ok, err := lock.TryLock(file)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			_ = lock.Unlock(file)
			t.Fatal("reply delivery did not hold the obligation lock")
		}
		settleSessionQuestionInChat(t, rootPath, h)
	}
	defer func() { askDeliveryLockedHook = previous }()
	a := askReply{post: askPost{Root: rootPath, From: h.From, Thread: h.Thread, Kind: h.Kind, Subject: h.Subject, Created: h.Created},
		id: h.ID, text: "inside lock"}
	text, err := a.deliver()
	if err != nil || text != "Delivered as an ordinary message; request was already closed." {
		t.Fatalf("delivery = %q, %v", text, err)
	}
	var delivered int
	for _, id := range inboxPrompts(t, rootPath) {
		m, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(rootPath, h.From), id+".md"))
		if err == nil && m.Body == "inside lock\n" {
			delivered++
			if m.Header.Kind != format.KindStatus || len(m.Header.Refs) != 0 {
				t.Fatalf("late mail is an answer: %+v", m.Header)
			}
		}
	}
	if delivered != 1 {
		t.Fatalf("owner reply deliveries = %d", delivered)
	}
	_, reduced, err := thread.ScanObligations([]thread.ScanRoot{{Root: rootPath}}, time.Now().Add(-thread.DefaultObligationMaxAge), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, ob := range reduced.Obligations {
		if ob.Opener.ID == h.ID && (ob.ClosedBy == nil || ob.ClosedBy.Kind != format.KindDecision) {
			t.Fatalf("history closer = %+v", ob.ClosedBy)
		}
	}
}

func TestAskReplyLockTimeoutStillDeliversOrdinaryMail(t *testing.T) {
	f, root, h := sessionQuestion(t)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("got %d posts, want one question", len(posts))
	}
	release, ok, err := lock.TryExclusive(filepath.Join(root, "meta", "reply-"+h.ID+".lock"))
	if err != nil || !ok {
		t.Fatalf("hold reply lock: ok=%t, %v", ok, err)
	}
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	previousWait := askReplyLockWait
	askReplyLockWait = 20 * time.Millisecond
	defer func() { askReplyLockWait = previousWait }()
	before := askInboxIDs(t, root, h.From)
	quit := make(chan struct{})
	f.s.owners.start(quit)
	t.Cleanup(func() { close(quit); f.s.owners.stop() })
	evt := f.ownerSignedAt(t, machineChanA, "/merge", time.Now(), nostr.Tag{"e", posts[0].ID.Hex(), "", "reply"})
	done := f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reply lock wait was not bounded")
	}
	assertOrdinaryOwnerMail(t, root, h.From, before, "/merge", evt.ID.Hex())
	if got := f.lastAgentPost(machineChanA); got != "Delivered as an ordinary message; reply lock unavailable." {
		t.Fatalf("acknowledgement = %q", got)
	}
	release()
	released = true
	beforeReplay := askInboxIDs(t, root, h.From)
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	if after := askInboxIDs(t, root, h.From); !slices.Equal(after, beforeReplay) {
		t.Fatalf("lock-timeout retry delivered twice: before %v, after %v", beforeReplay, after)
	}
}

func TestAskDeliveryWithoutLiveRequestStateBecomesOrdinaryMail(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "alpha"); err != nil {
		t.Fatal(err)
	}
	a := askReply{post: askPost{Root: root, From: "alpha", Thread: "p2p/alpha__user", Kind: format.KindQuestion}, id: "missing", text: "/merge"}
	text, err := a.deliver()
	if err != nil || text != "Delivered as an ordinary message; request state could not be read." {
		t.Fatalf("delivery with unknown live state = %q, %v", text, err)
	}
	assertOrdinaryOwnerMail(t, root, "alpha", nil, "/merge", a.event.ID.Hex())
}

func TestOwnerThreadReplyAnswersAsk(t *testing.T) {
	f, root, h := sessionQuestion(t)
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("got %d posts, want one question", len(posts))
	}
	quit := make(chan struct{})
	f.s.owners.start(quit)
	t.Cleanup(func() { close(quit); f.s.owners.stop() })
	evt := f.ownerSignedAt(t, machineChanA, "mirror off", time.Now(), nostr.Tag{"e", posts[0].ID.Hex(), "", "reply"})
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	ids := inboxPrompts(t, root)
	if len(ids) != 1 {
		t.Fatalf("inbox = %v, want one answer", ids)
	}
	m, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, h.From), ids[0]+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Header.From != "user" || m.Header.Kind != format.KindAnswer || m.Header.Thread != h.Thread ||
		!slices.Equal(m.Header.Refs, []string{h.ID}) || !slices.Contains(m.Header.Labels, "buzz") ||
		!slices.Contains(m.Header.Labels, "nostr:"+evt.ID.Hex()) || m.Body != evt.Content+"\n" {
		t.Fatalf("answer = %+v", m)
	}
	if got := f.lastAgentPost(machineChanA); got != "Answered." {
		t.Fatalf("acknowledgement = %q", got)
	}
	f.s.askTick(time.Now())
	if edits := f.agentEdits(machineChanA, posts[0].ID); len(edits) != 1 || !strings.HasSuffix(edits[0].Content, "\n\n→ Answered (Buzz)") {
		t.Fatalf("edited question = %+v", edits)
	}
}
