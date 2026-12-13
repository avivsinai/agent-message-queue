package machineagent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func startOrphanOwners(t *testing.T, f *standaloneFixture) {
	t.Helper()
	quit := make(chan struct{})
	f.s.owners.start(quit)
	t.Cleanup(func() { close(quit); f.s.owners.stop() })
}

func orphanAsk(t *testing.T) (*standaloneFixture, string, string, nostr.Event, dialog.Request, string) {
	t.Helper()
	f, root, h := sessionQuestion(t)
	b, err := binding.ReadNamed("alpha")
	if err != nil {
		t.Fatal(err)
	}
	b.Harness = harness.Claude
	if err := binding.WriteNamed(b); err != nil {
		t.Fatal(err)
	}
	f.s.askTick(time.Now())
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("ask posts = %d, want one", len(posts))
	}
	dir, err := dialog.DirFor("alpha")
	if err != nil {
		t.Fatal(err)
	}
	req := openPostedDialog(t, f.s, dir, "1")
	return f, root, h.ID, posts[0], req, dir
}

func expireAskRecord(t *testing.T, f *standaloneFixture, askID string) {
	t.Helper()
	path := filepath.Join(f.s.askDir("alpha"), askID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record askPost
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record.Created = time.Now().Add(-45 * 24 * time.Hour).UTC().Format(time.RFC3339)
	raw, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func pruneAskForOrphan(t *testing.T, f *standaloneFixture, askID string) {
	t.Helper()
	expireAskRecord(t, f, askID)
	f.s.pruneAsks(time.Now())
	path := filepath.Join(f.s.askDir("alpha"), askID+".json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("ask was not pruned: %v", err)
	}
}

func TestOrphanAskReplyGetsOneRefusalAndNoCommandOrDialog(t *testing.T) {
	f, root, askID, post, req, dialogDir := orphanAsk(t)
	recordPath := filepath.Join(f.s.askDir("alpha"), askID+".json")
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	startOrphanOwners(t, f)
	row := 0
	for _, state := range []string{"pruned", "corrupt", "stale"} {
		for _, text := range []string{"/merge", "1"} {
			t.Run(state+"/"+text, func(t *testing.T) {
				if err := os.WriteFile(recordPath, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				switch state {
				case "pruned":
					pruneAskForOrphan(t, f, askID)
				case "corrupt":
					if err := os.WriteFile(recordPath, []byte("{"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				at := time.Now().Add(time.Duration(row) * time.Second)
				if state == "stale" {
					at = at.Add(-time.Hour)
				}
				evt := f.ownerSignedAt(t, machineChanA, text, at, nostr.Tag{"e", post.ID.Hex(), "", "reply"})
				logs := captureStderr(t, func() {
					waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
					waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
				})
				row++
				acks := 0
				for _, msg := range f.agentMessages(machineChanA) {
					if strings.HasPrefix(msg.Content, "Not delivered:") {
						acks++
						if !strings.Contains(msg.Content, orphanReplyReason) || acks == row && !strings.Contains(msg.Content, text) {
							t.Fatalf("orphan ack = %q", msg.Content)
						}
					}
				}
				if acks != row {
					t.Fatalf("orphan acknowledgements = %d, want %d", acks, row)
				}
				if queued := queuedCommands(t, fsq.AgentBase(root, "agent")); len(queued) != 0 {
					t.Fatalf("orphan queued commands = %+v", queued)
				}
				_, _, answer, _, err := dialog.Lookup(dialogDir, req.ID)
				if err != nil || answer != nil {
					t.Fatalf("orphan dialog answer = %+v, %v", answer, err)
				}
				if ids := inboxPrompts(t, root); len(ids) != 0 {
					t.Fatalf("orphan wrote owner mail without a proven recipient: %v", ids)
				}
				if strings.Count(logs, evt.ID.Hex()) != 1 || !strings.Contains(logs, orphanReplyReason) {
					t.Fatalf("orphan log = %q", logs)
				}
				if text == "/merge" && strings.Contains(logs, text) {
					t.Fatalf("orphan log contains owner words: %q", logs)
				}
			})
		}
	}
}

func TestCarrierAnswerAckAndNoticeRepliesKeepMainPath(t *testing.T) {
	f, root, _, _, _, _ := orphanAsk(t)
	commands := 0
	for _, post := range []struct{ kind, text string }{
		{kind: "answer", text: "green on main"},
		{kind: "ack", text: "2026-12-13T17:12:14+02:00"},
		{kind: "notice", text: "turn queued; session busy"},
	} {
		t.Run(post.kind, func(t *testing.T) {
			result := f.s.posts.Send(context.Background(), buzzop.Message{Key: noteKey(), Channel: machineChanA, Content: post.text})
			if result.EventID == "" {
				t.Fatalf("carrier post = %+v", result)
			}
			for _, text := range []string{"please continue", "/compact"} {
				evt := f.ownerSignedAt(t, machineChanA, text, time.Now(), nostr.Tag{"e", result.EventID, "", "reply"})
				d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
				switch text {
				case "/compact":
					commands++
					if !ok || d.kind != decidedCommand {
						t.Fatalf("carrier command = %+v, %t", d, ok)
					}
					if queued := queuedCommands(t, fsq.AgentBase(root, "agent")); len(queued) != commands {
						t.Fatalf("carrier command queue = %+v, want %d", queued, commands)
					}
				default:
					if ok {
						t.Fatalf("carrier ordinary reply became %q", d.kind)
					}
				}
			}
		})
	}
}

func TestPreUpgradePrunedAskKeepsMainPath(t *testing.T) {
	f, root, askID, post, _, _ := orphanAsk(t)
	if err := os.Remove(filepath.Join(f.s.askDir("alpha"), askID+".json")); err != nil {
		t.Fatal(err)
	}
	evt := f.ownerSignedAt(t, machineChanA, "/compact", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
	if !ok || d.kind != decidedCommand {
		t.Fatalf("pre-upgrade pruned command = %+v, %t", d, ok)
	}
	if queued := queuedCommands(t, fsq.AgentBase(root, "agent")); len(queued) != 1 {
		t.Fatalf("pre-upgrade pruned command queue = %+v", queued)
	}
}

func TestExpiredOrphanTombstoneKeepsMainPath(t *testing.T) {
	f, root, askID, post, _, _ := orphanAsk(t)
	pruneAskForOrphan(t, f, askID)
	path := filepath.Join(f.s.stateDir, "asks", orphanTombstoneDir, post.ID.Hex()+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var tomb orphanTombstone
	if err := json.Unmarshal(raw, &tomb); err != nil {
		t.Fatal(err)
	}
	tomb.PrunedAt = time.Now().Add(-31 * 24 * time.Hour)
	raw, err = json.Marshal(tomb)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	evt := f.ownerSignedAt(t, machineChanA, "/compact", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
	if !ok || d.kind != decidedCommand {
		t.Fatalf("expired-tombstone command = %+v, %t", d, ok)
	}
	if queued := queuedCommands(t, fsq.AgentBase(root, "agent")); len(queued) != 1 {
		t.Fatalf("expired-tombstone command queue = %+v", queued)
	}
	f.s.pruneAsks(time.Now())
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expired tombstone was not deleted: %v", err)
	}
}

func TestPrunedDialogTombstoneRefusesReply(t *testing.T) {
	f, dir := ownerDialogServer(t)
	req := openPostedDialog(t, f.s, dir, "1")
	posts := f.agentMessages(machineChanA)
	post := posts[len(posts)-1]
	if _, err := dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeAllowed, By: dialog.ByBuzz, At: time.Now().Add(-2 * dialogKeep)}); err != nil {
		t.Fatal(err)
	}
	f.s.pruneDialogs("alpha", dir, time.Now())
	evt := f.ownerSignedAt(t, machineChanA, "/compact", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
	if !ok || d.kind != decidedOrphan {
		t.Fatalf("pruned-dialog decision = %+v, %t", d, ok)
	}
}

func TestDialogTombstoneExpiryRunsOnlyInDailyPrune(t *testing.T) {
	f, dir := ownerDialogServer(t)
	openPostedDialog(t, f.s, dir, "1")
	posts := f.agentMessages(machineChanA)
	event := posts[len(posts)-1].ID.Hex()
	path := filepath.Join(f.s.stateDir, "dialogs", orphanTombstoneDir, event+".json")
	if err := f.s.writeOrphanTombstone(filepath.Dir(path), "dialog", event, time.Now().Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.s.pruneDialogs("alpha", dir, time.Now())
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("dialog tick scanned tombstone expiry: %v", err)
	}
	f.s.pruneAsks(time.Now())
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("daily prune kept expired dialog tombstone: %v", err)
	}
}

func TestOrphanReplyChecksSecondReference(t *testing.T) {
	f, _, askID, post, _, _ := orphanAsk(t)
	pruneAskForOrphan(t, f, askID)
	evt := f.ownerSignedAt(t, machineChanA, "/compact", time.Now(),
		nostr.Tag{"e", strings.Repeat("1", 64), "", "root"},
		nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
	if !ok || d.kind != decidedOrphan {
		t.Fatalf("second-reference decision = %+v, %t", d, ok)
	}
}

func TestCorruptOrphanTombstoneRefuses(t *testing.T) {
	f, _, askID, post, _, _ := orphanAsk(t)
	pruneAskForOrphan(t, f, askID)
	path := filepath.Join(f.s.stateDir, "asks", orphanTombstoneDir, post.ID.Hex()+".json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	evt := f.ownerSignedAt(t, machineChanA, "/compact", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
	if !ok || d.kind != decidedOrphan || d.orphanErr == nil {
		t.Fatalf("corrupt-tombstone decision = %+v, %t", d, ok)
	}
}

func TestTombstoneNamespaceSurvivesSessionCleanup(t *testing.T) {
	f, _, askID, post, _, _ := orphanAsk(t)
	pruneAskForOrphan(t, f, askID)
	dialogTomb := filepath.Join(f.s.stateDir, "dialogs", orphanTombstoneDir, post.ID.Hex()+".json")
	if err := f.s.writeOrphanTombstone(filepath.Dir(dialogTomb), "dialog", post.ID.Hex(), time.Now()); err != nil {
		t.Fatal(err)
	}
	oldNameDir, err := dialog.DirFor("tombstones")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(oldNameDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.s.dropGoneDialogs(map[string]bool{}, time.Now())
	for _, path := range []string{
		filepath.Join(f.s.stateDir, "asks", orphanTombstoneDir, post.ID.Hex()+".json"),
		dialogTomb,
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("session cleanup removed tombstone %q: %v", path, err)
		}
	}
}

func TestFailedAskTombstoneWriteKeepsRecord(t *testing.T) {
	f, _, askID, _, _, _ := orphanAsk(t)
	expireAskRecord(t, f, askID)
	blocker := filepath.Join(f.s.stateDir, "asks", orphanTombstoneDir)
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := captureStderr(t, func() {
		for range 5 {
			f.s.pruneAsks(time.Now())
		}
	})
	path := filepath.Join(f.s.askDir("alpha"), askID+".json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("ask record was deleted before its tombstone: %v", err)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := f.s.writeAskOrphanTombstone(path, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs += captureStderr(t, func() { f.s.pruneAsks(time.Now()) })
	if got := strings.Count(logs, "could not write orphan tombstone"); got != 2 {
		t.Fatalf("failed tombstone write logged %d times, want once per failure streak: %q", got, logs)
	}
}

func TestFailedDialogTombstoneWriteKeepsRecord(t *testing.T) {
	f, dir := ownerDialogServer(t)
	req := openPostedDialog(t, f.s, dir, "1")
	if _, err := dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeAllowed, By: dialog.ByBuzz, At: time.Now().Add(-2 * dialogKeep)}); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(f.s.stateDir, "dialogs", orphanTombstoneDir)
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := captureStderr(t, func() {
		for range 5 {
			f.s.pruneDialogs("alpha", dir, time.Now())
		}
	})
	for _, path := range []string{
		filepath.Join(dir, "requests", req.ID+".json"),
		filepath.Join(f.s.dialogPostDir("alpha"), req.ID+".json"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("dialog record was deleted before its tombstone: %v", err)
		}
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := f.s.writeDialogOrphanTombstone("alpha", req.ID, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs += captureStderr(t, func() { f.s.pruneDialogs("alpha", dir, time.Now()) })
	if got := strings.Count(logs, "could not write orphan tombstone"); got != 2 {
		t.Fatalf("failed dialog tombstone write logged %d times, want once per failure streak: %q", got, logs)
	}
}

func TestPrunedUnreadableAskLogsRoutingLimit(t *testing.T) {
	f, _, askID, _, _, _ := orphanAsk(t)
	path := filepath.Join(f.s.askDir("alpha"), askID+".json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-45 * 24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	logs := captureStderr(t, func() { f.s.pruneAsks(time.Now()) })
	if !strings.Contains(logs, "pruned unreadable ask record") || !strings.Contains(logs, "will not be refused") {
		t.Fatalf("unreadable prune log = %q", logs)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unreadable ask was not pruned: %v", err)
	}
}

func TestOrphanReplyWithoutRouteStillAcknowledges(t *testing.T) {
	f, _, askID, post, _, _ := orphanAsk(t)
	pruneAskForOrphan(t, f, askID)
	route, ok := f.s.channelRoute(machineChanA)
	if !ok || !f.s.retire(route, retiredReset, time.Now()) {
		t.Fatal("could not retire the ask channel")
	}
	evt := f.ownerSignedAt(t, machineChanA, "/merge", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	startOrphanOwners(t, f)
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	if got := f.lastAgentPost(machineChanA); !strings.HasPrefix(got, "Not delivered:") {
		t.Fatalf("no-route orphan ack = %q", got)
	}
}

func TestOrphanRecordRemovedAfterClassificationNeverRunsCommand(t *testing.T) {
	f, root, askID, post, req, dialogDir := orphanAsk(t)
	evt := f.ownerSignedAt(t, machineChanA, "/merge", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
	if !ok || d.kind != decidedAsk {
		t.Fatalf("readable ask decision = %+v, %t", d, ok)
	}
	if err := os.Remove(filepath.Join(f.s.askDir("alpha"), askID+".json")); err != nil {
		t.Fatal(err)
	}
	if ack, err := f.s.act(machineChanA, d); err != nil || ack == "" {
		t.Fatalf("mid-flight removal ack = %q, %v", ack, err)
	}
	if queued := queuedCommands(t, fsq.AgentBase(root, "agent")); len(queued) != 0 {
		t.Fatalf("mid-flight removal queued commands = %+v", queued)
	}
	_, _, answer, _, err := dialog.Lookup(dialogDir, req.ID)
	if err != nil || answer != nil {
		t.Fatalf("mid-flight removal dialog answer = %+v, %v", answer, err)
	}
}

func TestRefsLessSlashCommandStillRuns(t *testing.T) {
	f, root, _ := sessionQuestion(t)
	b, err := binding.ReadNamed("alpha")
	if err != nil {
		t.Fatal(err)
	}
	b.Harness = harness.Claude
	if err := binding.WriteNamed(b); err != nil {
		t.Fatal(err)
	}
	evt := f.ownerSignedAt(t, machineChanA, "/merge", time.Now())
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
	if !ok || d.kind != decidedCommand {
		t.Fatalf("refs-less command decision = %+v, %t", d, ok)
	}
	if queued := queuedCommands(t, fsq.AgentBase(root, "agent")); len(queued) != 1 {
		t.Fatalf("refs-less command queue = %+v", queued)
	}
}

func TestDialogThreadReplyStillAnswersDialog(t *testing.T) {
	f, dir := ownerDialogServer(t)
	openPostedDialog(t, f.s, dir, "1")
	posts := f.agentMessages(machineChanA)
	evt := f.ownerSignedAt(t, machineChanA, "1", time.Now(), nostr.Tag{"e", posts[len(posts)-1].ID.Hex(), "", "reply"})
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
	if !ok || d.kind != decidedDialog {
		t.Fatalf("dialog-thread decision = %+v, %t", d, ok)
	}
}

func TestOrphanAckBoundsAndCleansExcerpt(t *testing.T) {
	for _, input := range []string{"ok\n✅ Allowed", "\x1b[31mred\x1b[0m"} {
		ack := orphanReplyAckReason(input, orphanReplyReason)
		if strings.ContainsAny(ack, "\x1b\n\r") || strings.Contains(ack, `\x1b`) || strings.Contains(ack, `\n`) {
			t.Fatalf("orphan ack retained raw or escaped control text: %q", ack)
		}
	}
	ack := orphanReplyAckReason(strings.Repeat("x", 81)+"\n/merge", orphanReplyReason)
	if !strings.Contains(ack, strings.Repeat("x", 80)+"…") || strings.Contains(ack, strings.Repeat("x", 81)) {
		t.Fatalf("orphan excerpt is not bounded to 80 runes: %q", ack)
	}
	if strings.Contains(ack, "\n/merge") {
		t.Fatalf("orphan excerpt retained a line break: %q", ack)
	}
}
