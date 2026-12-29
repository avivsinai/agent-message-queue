package machineagent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func externalDialogRequest(now time.Time) dialog.Request {
	req := dialog.Request{
		ID: dialog.NewID(), Harness: "claude", Tool: "Bash", Text: "fixture action",
		ApprovalRequest: "g-1234567890abcdef1234567890abcdef",
		Options: []dialog.Option{
			{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce},
			{N: 2, Label: "Deny", Value: "deny", Deny: true, Scope: dialog.ScopeOnce},
		},
		OpenedAt: now, ExpiresAt: now.Add(time.Hour), Complete: true,
	}
	req.Text = dialog.ExternalCommandText(req, "fixture action")
	return req
}

func TestExternalDialogStoresSignedProofAndSendsRetryNudge(t *testing.T) {
	f, dir := ownerDialogServer(t)
	now := time.Now()
	req := externalDialogRequest(now)
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	f.s.dialogTick(now)
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 || !strings.Contains(posts[0].Content, "One-way door\n\n"+dialog.ExternalCommand(req)) || strings.Contains(posts[0].Content, "React ✅") {
		t.Fatalf("external post = %+v", posts)
	}
	f.startMachine(t)
	evt := f.ownerSignedAt(t, machineChanA, dialog.ExternalCommand(req), now,
		nostr.Tag{"e", posts[0].ID.Hex(), "", "reply"})
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	_, _, answer, _, err := dialog.Lookup(dir, req.ID)
	if err != nil || answer == nil || answer.Option != 1 || answer.Event != evt.ID.Hex() ||
		len(answer.SignedEvent) == 0 || answer.ReceivedAt.IsZero() || answer.Agent != f.s.id.Agent ||
		answer.Channel != machineChanA || answer.PostEvent != posts[0].ID.Hex() {
		t.Fatalf("external answer = %+v, %v", answer, err)
	}
	bound, err := binding.ReadNamed("alpha")
	if err != nil {
		t.Fatal(err)
	}
	prompts := inboxPrompts(t, bound.Root)
	if len(prompts) != 1 || prompts[0] != "gate-answer-"+req.ApprovalRequest {
		t.Fatalf("retry notices = %v", prompts)
	}
	notice, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(bound.Root, "agent"), prompts[0]+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if proof, ok, err := format.ParseOwnerProof(notice.Header.Context); err != nil || !ok || proof != chatProof {
		t.Fatalf("notice owner proof = %+v, %t, %v", proof, ok, err)
	}
}

// Review finding: the notice must name the proof that the owner gave.
func TestExternalAnswerProofNamesWhatTheBoardChecked(t *testing.T) {
	for approved, want := range map[bool]string{true: format.OwnerProofPasskey, false: format.OwnerProofClick} {
		if proof := externalAnswerProof(dialog.ByBoard, approved)[format.OwnerProofKey]; proof != (format.OwnerProof{Surface: format.OwnerSurfaceBoard, Proof: want}) {
			t.Fatalf("approved=%t: owner proof = %+v, want %s", approved, proof, want)
		}
	}
}

func TestExternalDialogRejectsNoncanonicalApprovalBeforeRecording(t *testing.T) {
	f, dir := ownerDialogServer(t)
	now := time.Now()
	req := externalDialogRequest(now)
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	f.s.dialogTick(now)
	post := f.agentMessages(machineChanA)[0]
	evt := f.ownerSignedAt(t, machineChanA, "@agent "+dialog.ExternalCommand(req), now,
		nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	if _, _, ok := f.s.dialogReplyOf(f.ownerMsg(machineChanA, evt)); ok {
		t.Fatal("noncanonical signed reply was accepted")
	}
	_, _, answer, _, err := dialog.Lookup(dir, req.ID)
	if err != nil || answer != nil {
		t.Fatalf("noncanonical answer = %+v, %v", answer, err)
	}
	bound, err := binding.ReadNamed("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if prompts := inboxPrompts(t, bound.Root); len(prompts) != 0 {
		t.Fatalf("noncanonical retry notices = %v", prompts)
	}
}

func TestExternalDialogMailboxDenialDoesNotRequestRetry(t *testing.T) {
	f, dir := ownerDialogServer(t)
	now := time.Now()
	req := externalDialogRequest(now)
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	f.s.dialogTick(now)
	post := f.agentMessages(machineChanA)[0]
	f.startMachine(t)
	evt := f.ownerSignedAt(t, machineChanA, "no", now, nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
	bound, err := binding.ReadNamed("alpha")
	if err != nil {
		t.Fatal(err)
	}
	id := "gate-answer-" + req.ApprovalRequest + ".md"
	var raw []byte
	for _, inbox := range []string{fsq.AgentInboxNew(bound.Root, "agent"), fsq.AgentInboxCur(bound.Root, "agent")} {
		if data, err := os.ReadFile(filepath.Join(inbox, id)); err == nil {
			raw = data
		}
	}
	text := string(raw)
	if !strings.Contains(text, "not approved") || !strings.Contains(text, "must not be retried") || strings.Contains(text, "retry the exact same call") {
		t.Fatalf("mailbox denial notice = %q", text)
	}
}

func TestExternalDialogNativeNoticeMatchesDecision(t *testing.T) {
	for _, test := range []struct {
		name, answer, want string
	}{
		{name: "approved", answer: "allow", want: "Approved request "},
		{name: "denied", answer: "no", want: "Denied request "},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := standalone(t)
			bound := binding.Binding{Name: "alpha", Carrier: binding.CarrierNative, Harness: "claude",
				Root: t.TempDir(), Target: "claude:fixture", NativeSession: "native-session"}
			if err := binding.WriteNamed(bound); err != nil {
				t.Fatal(err)
			}
			activeChannel(t, f.s, bound, machineChanA)
			f.groupState(t, machineChanA)
			dir, err := dialog.DirFor("alpha")
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			req := externalDialogRequest(now)
			if err := dialog.Open(dir, req); err != nil {
				t.Fatal(err)
			}
			f.s.dialogTick(now)
			post := f.agentMessages(machineChanA)[0]
			f.startMachine(t)
			text := test.answer
			if text == "allow" {
				text = dialog.ExternalCommand(req)
			}
			evt := f.ownerSignedAt(t, machineChanA, text, now, nostr.Tag{"e", post.ID.Hex(), "", "reply"})
			waitClosed(t, f.s.Owner(buzzop.Inbound{Channel: machineChanA, Event: evt}))
			found := false
			for _, post := range f.agentMessages(machineChanA) {
				if strings.Contains(post.Content, test.want+req.ApprovalRequest) && strings.Contains(post.Content, "session is idle") {
					found = true
				}
			}
			if !found {
				t.Fatalf("native notices = %+v", f.agentMessages(machineChanA))
			}
		})
	}
}

func TestExternalDialogPublishesRefusalNotice(t *testing.T) {
	f, dir := ownerDialogServer(t)
	now := time.Now()
	req := externalDialogRequest(now)
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	refusal := dialog.ExternalRefusal{Request: req.ApprovalRequest,
		Attempt: "a-1234567890abcdef1234567890abcdef", Reason: "signed action differs from the current tool input", At: now}
	if err := dialog.RecordExternalRefusal(dir, refusal); err != nil {
		t.Fatal(err)
	}
	f.s.dialogTick(now)
	f.s.dialogTick(now.Add(time.Second))
	found := false
	for _, post := range f.agentMessages(machineChanA) {
		if strings.Contains(post.Content, refusal.Attempt) && strings.Contains(post.Content, refusal.Reason) && strings.Contains(post.Content, "did not execute") {
			found = true
		}
	}
	if !found {
		t.Fatalf("refusal notices = %+v", f.agentMessages(machineChanA))
	}
	remaining, err := dialog.ExternalRefusals(dir, req.ApprovalRequest)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("published refusal notices = %+v, %v", remaining, err)
	}
}

func TestExternalDialogRejectsOrdinaryAllowAndReaction(t *testing.T) {
	f, dir := ownerDialogServer(t)
	now := time.Now()
	req := externalDialogRequest(now)
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	f.s.dialogTick(now)
	post := f.agentMessages(machineChanA)[0]
	f.ownerReacts(t, machineChanA, post.ID, "✅")
	f.s.dialogTick(now)
	if _, _, answer, _, _ := dialog.Lookup(dir, req.ID); answer != nil {
		t.Fatalf("reaction approved external dialog: %+v", answer)
	}
	message := f.ownerSignedAt(t, machineChanA, "yes", now, nostr.Tag{"e", post.ID.Hex(), "", "reply"})
	if _, _, ok := f.s.dialogReplyOf(f.ownerMsg(machineChanA, message)); ok {
		t.Fatal("ordinary yes approved an external dialog")
	}
	f.ownerReacts(t, machineChanA, post.ID, "❌")
	f.s.dialogTick(now.Add(reactionPollInterval))
	if _, _, answer, _, _ := dialog.Lookup(dir, req.ID); answer == nil || answer.Option != 2 {
		t.Fatalf("denial reaction = %+v", answer)
	}
}

func TestExternalDialogUsesRequestDeadlineInsteadOfExitedHook(t *testing.T) {
	f, dir := ownerDialogServer(t)
	now := time.Now()
	req := externalDialogRequest(now)
	req.PID = 1 // an exited hook must not expire a live external request
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	f.s.dialogTick(now)
	if _, resolved, err := dialog.ReadResolved(dir, req.ID); err != nil || resolved {
		t.Fatalf("external dialog expired early: %+v, %v", resolved, err)
	}
	f.s.dialogTick(req.ExpiresAt.Add(time.Second))
	resolved, found, err := dialog.ReadResolved(dir, req.ID)
	if err != nil || !found || resolved.Outcome != dialog.OutcomeExpired {
		t.Fatalf("external deadline = %+v, %t, %v", resolved, found, err)
	}
}

type externalNoticePosts struct {
	posts
	mu   sync.Mutex
	fail bool
	keys []buzzop.Key
}

func (p *externalNoticePosts) Send(ctx context.Context, message buzzop.Message) buzzop.Result {
	p.mu.Lock()
	fail := p.fail
	p.keys = append(p.keys, message.Key)
	p.mu.Unlock()
	if fail {
		return buzzop.Result{Outcome: buzzop.NotSent, Reason: buzzop.ReasonNoConnection}
	}
	return p.posts.Send(ctx, message)
}

func (p *externalNoticePosts) setFailed(fail bool) {
	p.mu.Lock()
	p.fail = fail
	p.mu.Unlock()
}

func (p *externalNoticePosts) sentKeys() []buzzop.Key {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]buzzop.Key(nil), p.keys...)
}

// Regression: a committed answer must retain its retry notice when the first
// native-owner send is not accepted.
func TestExternalAnswerNoticeRetriesAfterCommittedAnswer(t *testing.T) {
	f := standalone(t)
	bound := binding.Binding{Name: "alpha", Carrier: binding.CarrierNative, Harness: "claude",
		Root: t.TempDir(), Target: "claude:fixture", NativeSession: "native-session"}
	if err := binding.WriteNamed(bound); err != nil {
		t.Fatal(err)
	}
	activeChannel(t, f.s, bound, machineChanA)
	f.groupState(t, machineChanA)
	dir, err := dialog.DirFor("alpha")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	req := externalDialogRequest(now)
	req.PID = 1
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	f.s.dialogTick(now)
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("dialog posts = %+v", posts)
	}
	message := f.ownerSignedAt(t, machineChanA, dialog.ExternalCommand(req), now, nostr.Tag{"e", posts[0].ID.Hex(), "", "reply"})
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, message))
	if !ok {
		t.Fatal("owner command was not recognized")
	}
	sender := &externalNoticePosts{posts: f.s.posts, fail: true}
	f.s.posts = sender
	// Fail the native retry notice after the answer commits, then restore the
	// transport. A later dialog tick and a repeated answer must retry the
	// committed notice instead of dropping it with won=false.
	if _, err := f.s.act(machineChanA, d); err != nil {
		t.Fatal(err)
	}
	sender.setFailed(false)
	f.s.dialogTick(now.Add(time.Second))
	assertNotices := func(wantEvents, wantSends int) {
		t.Helper()
		var notices int
		for _, event := range f.agentMessages(machineChanA) {
			if strings.Contains(event.Content, "Approved request "+req.ApprovalRequest) {
				notices++
			}
		}
		keys := sender.sentKeys()
		if notices != wantEvents || len(keys) != wantSends {
			t.Fatalf("notices = %d, send keys = %v; want events=%d sends=%d", notices, keys, wantEvents, wantSends)
		}
		for _, key := range keys {
			if key != buzzop.Key("gate-answer/"+req.ApprovalRequest) {
				t.Fatalf("notice key = %q", key)
			}
		}
	}
	// The tick alone must deliver the committed notice before any repeated act.
	assertNotices(1, 2)
	_, _ = f.s.act(machineChanA, d)
	assertNotices(1, 2)
}

func TestExternalAnswerNoticeConcurrentRetriesStayBounded(t *testing.T) {
	f := standalone(t)
	bound := binding.Binding{Name: "alpha", Carrier: binding.CarrierNative, Harness: "claude",
		Root: t.TempDir(), Target: "claude:fixture", NativeSession: "native-session"}
	if err := binding.WriteNamed(bound); err != nil {
		t.Fatal(err)
	}
	activeChannel(t, f.s, bound, machineChanA)
	f.groupState(t, machineChanA)
	dir, err := dialog.DirFor("alpha")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	req := externalDialogRequest(now)
	req.PID = 1
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	f.s.dialogTick(now)
	posts := f.agentMessages(machineChanA)
	if len(posts) != 1 {
		t.Fatalf("dialog posts = %+v", posts)
	}
	message := f.ownerSignedAt(t, machineChanA, dialog.ExternalCommand(req), now, nostr.Tag{"e", posts[0].ID.Hex(), "", "reply"})
	d, ok := f.s.decideOwner(f.ownerMsg(machineChanA, message))
	if !ok || d.kind != decidedDialog {
		t.Fatal("owner command was not recognized")
	}
	if _, won, err := writeAnswer(d.dir, d.answer); err != nil || !won {
		t.Fatalf("answer = %t, %v", won, err)
	}
	sender := &externalNoticePosts{posts: f.s.posts, fail: true}
	f.s.posts = sender
	start := make(chan struct{})
	var workers sync.WaitGroup
	for range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			f.s.notifyExternalAnswer(machineChanA, d.dir, d.answer.ID)
		}()
	}
	close(start)
	workers.Wait()
	keys := sender.sentKeys()
	if len(keys) != 8 {
		t.Fatalf("concurrent sends = %d, want 8", len(keys))
	}
	for _, key := range keys {
		if key != buzzop.Key("gate-answer/"+req.ApprovalRequest) {
			t.Fatalf("notice key = %q", key)
		}
	}
	_, _, answer, _, err := dialog.Lookup(dir, req.ID)
	if err != nil || answer == nil || answer.NoticeAttempts != len(keys) || answer.NoticePending {
		t.Fatalf("notice state = %+v, sends = %d, %v", answer, len(keys), err)
	}
}

func TestExternalAnswerNoticeRefusesSymlinkedLock(t *testing.T) {
	f := standalone(t)
	bound := binding.Binding{Name: "alpha", Carrier: binding.CarrierNative, Harness: "claude",
		Root: t.TempDir(), Target: "claude:fixture", NativeSession: "native-session"}
	if err := binding.WriteNamed(bound); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("alpha")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	req := externalDialogRequest(now)
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	won, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz, At: now})
	if err != nil || !won {
		t.Fatalf("answer = %t, %v", won, err)
	}
	sender := &externalNoticePosts{posts: f.s.posts}
	f.s.posts = sender
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "answer-notice.lock")); err != nil {
		t.Fatal(err)
	}
	logged := captureStderr(t, func() { f.s.notifyExternalAnswer(machineChanA, dir, req.ID) })
	if !strings.Contains(logged, "machine agent: external approval notice lock:") {
		t.Fatalf("missing lock failure log: %q", logged)
	}
	if keys := sender.sentKeys(); len(keys) != 0 {
		t.Fatalf("symlinked lock allowed sends: %v", keys)
	}
	content, err := os.ReadFile(target)
	if err != nil || string(content) != "unchanged" {
		t.Fatalf("lock target changed: %q, %v", content, err)
	}
	_, _, answer, _, err := dialog.Lookup(dir, req.ID)
	if err != nil || answer == nil || !answer.NoticePending || answer.NoticeAttempts != 0 {
		t.Fatalf("symlinked lock changed notice state: %+v, %v", answer, err)
	}
}
