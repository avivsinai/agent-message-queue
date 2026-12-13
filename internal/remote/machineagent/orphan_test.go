package machineagent

import (
	"context"
	"errors"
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
	"github.com/avivsinai/agent-message-queue/internal/remote/mirror"
)

type orphanDeadlineProbe struct {
	*relayProbe
	deadline time.Time
}

func (p *orphanDeadlineProbe) Lookup(ctx context.Context, eventID string) (bool, error) {
	p.deadline, _ = ctx.Deadline()
	return p.relayProbe.Lookup(ctx, eventID)
}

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
					if err := os.Remove(recordPath); err != nil {
						t.Fatal(err)
					}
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

func TestOrphanLookupFailureDoesNotRunCommand(t *testing.T) {
	f, root, askID, post, _, _ := orphanAsk(t)
	if err := os.Remove(filepath.Join(f.s.askDir("alpha"), askID+".json")); err != nil {
		t.Fatal(err)
	}
	probe := &orphanDeadlineProbe{relayProbe: &relayProbe{Transport: f.s.direct, lookupErr: errors.New("lookup unavailable")}}
	f.s.direct = probe
	evt := f.ownerSignedAt(t, machineChanA, "/merge", time.Now(), nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	startOrphanOwners(t, f)
	logs := captureStderr(t, func() {
		waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	})
	if got := f.lastAgentPost(machineChanA); !strings.Contains(got, orphanLookupReason) {
		t.Fatalf("lookup-failure ack = %q", got)
	}
	if queued := queuedCommands(t, fsq.AgentBase(root, "agent")); len(queued) != 0 {
		t.Fatalf("lookup failure queued commands = %+v", queued)
	}
	if probe.lookups.Load() != 1 || !strings.Contains(logs, "lookup unavailable") {
		t.Fatalf("lookup calls/log = %d / %q", probe.lookups.Load(), logs)
	}
	if remaining := time.Until(probe.deadline); remaining <= 0 || remaining > orphanLookupTimeout {
		t.Fatalf("lookup deadline remaining = %s, want within %s", remaining, orphanLookupTimeout)
	}
}

func TestOwnerAuthoredRootIsNotAnOrphan(t *testing.T) {
	f, root, _, _, _, _ := orphanAsk(t)
	own := f.ownerSignedAt(t, machineChanA, "status?", time.Now())
	f.relay.Inject(own)
	evt := f.ownerSignedAt(t, machineChanA, "/merge", time.Now(), nostr.Tag{"e", own.ID.Hex(), "", "reply"})
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
	if !ok || d.kind != decidedCommand {
		t.Fatalf("owner-root command decision = %+v, %t", d, ok)
	}
	if queued := queuedCommands(t, fsq.AgentBase(root, "agent")); len(queued) != 1 {
		t.Fatalf("owner-root command queue = %+v", queued)
	}
}

func TestLiveSessionThreadReplyKeepsSessionPath(t *testing.T) {
	f, root, _, _, _, _ := orphanAsk(t)
	result := f.s.posts.Send(context.Background(), buzzop.Message{Key: noteKey(), Channel: machineChanA, Content: "▶ run the tests\nall green"})
	if result.EventID == "" {
		t.Fatalf("mirror post = %+v", result)
	}
	dir, err := mirror.DirFor("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeMirrorClaim(filepath.Join(dir, "posted", "turn.json"), mirrorClaim{
		dialogPost: dialogPost{Channel: machineChanA, Event: result.EventID},
	}); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"please continue", "/compact"} {
		evt := f.ownerSignedAt(t, machineChanA, text, time.Now(), nostr.Tag{"e", result.EventID, "", "reply"})
		d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, evt))
		switch text {
		case "/compact":
			if !ok || d.kind != decidedCommand {
				t.Fatalf("session-thread command = %+v, %t", d, ok)
			}
			if queued := queuedCommands(t, fsq.AgentBase(root, "agent")); len(queued) != 1 {
				t.Fatalf("session-thread command queue = %+v", queued)
			}
		default:
			if ok {
				t.Fatalf("session-thread ordinary reply became %q", d.kind)
			}
		}
	}
}

func TestOrphanReplyWithoutRouteStillAcknowledges(t *testing.T) {
	f, _, askID, post, _, _ := orphanAsk(t)
	if err := os.Remove(filepath.Join(f.s.askDir("alpha"), askID+".json")); err != nil {
		t.Fatal(err)
	}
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
