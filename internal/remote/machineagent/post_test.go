package machineagent

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
)

// privateReason is a relay reason a log line must not copy.
const privateReason = "private-sentinel\n\x1b ack timeout"

var (
	unconfirmed = &buzzop.Result{Outcome: buzzop.Unknown, Reason: privateReason}
	notSentPost = &buzzop.Result{Outcome: buzzop.NotSent, Reason: privateReason}
)

// scriptedPosts is a transport whose sends return the set result, or go
// through to Transport while none is set. unconfirmed is a send whose
// acknowledgement timed out; notSentPost is a send with no relay connection.
type scriptedPosts struct {
	Transport
	result *atomic.Pointer[buzzop.Result]
}

func (p scriptedPosts) Send(ctx context.Context, m buzzop.Message) buzzop.Result {
	if r := p.result.Load(); r != nil {
		return *r
	}
	return p.Transport.Send(ctx, m)
}

// scriptPosts routes the fixture's posts through scriptedPosts and returns
// the result to set.
func (f *standaloneFixture) scriptPosts() *atomic.Pointer[buzzop.Result] {
	result := &atomic.Pointer[buzzop.Result]{}
	f.s.posts = boundedPosts{s: f.s, t: scriptedPosts{Transport: f.s.direct, result: result}}
	return result
}

// captureStderr returns what fn writes to stderr. Workers that fn starts
// must also stop inside fn.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan string, 1)
	go func() {
		out, _ := io.ReadAll(r)
		read <- string(out)
	}()
	old := os.Stderr
	os.Stderr = w
	func() {
		defer func() { os.Stderr = old }()
		fn()
	}()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out := <-read
	_ = r.Close()
	return out
}

// linesAbout returns the lines of logged that name eventID.
func linesAbout(logged, eventID string) []string {
	var lines []string
	for _, line := range strings.Split(logged, "\n") {
		if strings.Contains(line, eventID) {
			lines = append(lines, line)
		}
	}
	return lines
}

// noticesOf returns the messages from amq-remote in b's inbox (new and cur).
func noticesOf(t *testing.T, b binding.Binding) []format.Message {
	t.Helper()
	var out []format.Message
	for _, dir := range []string{fsq.AgentInboxNew(b.Root, b.Handle), fsq.AgentInboxCur(b.Root, b.Handle)} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			msg, err := format.ReadMessageFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if msg.Header.From == "amq-remote" {
				out = append(out, msg)
			}
		}
	}
	return out
}

// timedOutPrompt runs one owner turn that ends with no reply and returns
// the fixture, the binding, the event id and the prompt.
func timedOutPrompt(t *testing.T) (*standaloneFixture, binding.Binding, string, format.Message) {
	t.Helper()
	f, b := mailboxRoute(t)
	f.s.startup.Timeout = 300 * time.Millisecond
	stop := f.machine(t)
	in := f.ownerSays(t, machineChanA, "hi")
	done := f.s.Owner(in)
	_, prompt := promptOf(t, b)
	waitClosed(t, done)
	stop()
	return f, b, in.Event.ID.Hex(), prompt
}

// uncertainTurn runs one owner turn whose reply the relay does not
// confirm, without the background sweep: these callers assert the turn's
// immediate report. fault, when set, runs before the reply. It returns the
// fixture, the binding, the event id, the prompt, the reply id and what the
// turn logged.
func uncertainTurn(t *testing.T, answer string, fault func(s *Agent, b binding.Binding, eventID string) error) (*standaloneFixture, binding.Binding, string, format.Message, string, string) {
	t.Helper()
	f, b := mailboxRoute(t)
	result := f.scriptPosts()
	in := f.ownerSays(t, machineChanA, "say hi")
	eventID := in.Event.ID.Hex()
	var prompt format.Message
	var replyID string
	logged := captureStderr(t, func() {
		quit := make(chan struct{})
		f.s.owners.start(quit)
		defer func() { close(quit); f.s.owners.stop() }()
		done := f.s.Owner(in)
		id, promptMessage := promptOf(t, b)
		prompt = promptMessage
		if fault != nil {
			if err := fault(f.s, b, eventID); err != nil {
				t.Fatal(err)
			}
		}
		result.Store(unconfirmed)
		replyID = replyAs(t, b.Root, prompt.Header.Thread, id, format.KindAnswer, answer)
		waitClosed(t, done)
	})
	return f, b, eventID, prompt, replyID, logged
}

// runOwnerTurn runs one owner turn on f. before runs after the prompt arrives
// and before the agent replies with answer. It returns the event id, the
// prompt and the reply id.
func runOwnerTurn(t *testing.T, f *standaloneFixture, b binding.Binding, answer string, before func(eventID string)) (string, format.Message, string) {
	t.Helper()
	stop := f.machine(t)
	in := f.ownerSays(t, machineChanA, "say hi")
	eventID := in.Event.ID.Hex()
	done := f.s.Owner(in)
	id, prompt := promptOf(t, b)
	before(eventID)
	replyID := replyAs(t, b.Root, prompt.Header.Thread, id, format.KindAnswer, answer)
	waitClosed(t, done)
	stop()
	return eventID, prompt, replyID
}

func checkFinalState(t *testing.T, s *Agent, eventID string, want finalPost) {
	t.Helper()
	if got := s.finalPostState(eventID); got != want {
		t.Fatalf("final post state = %q; want %q", got, want)
	}
}

// checkUncertainNotice checks that the final post of eventID is uncertain,
// that b's handle has exactly one notice about it, and that stderr has
// exactly one line about it, with ids only.
func checkUncertainNotice(t *testing.T, s *Agent, b binding.Binding, logged, eventID string, prompt format.Message, replyID, answer string) {
	t.Helper()
	checkFinalState(t, s, eventID, finalPostUncertain)
	notices := noticesOf(t, b)
	if len(notices) != 1 {
		t.Fatalf("notices = %d; want one: %+v", len(notices), notices)
	}
	n := notices[0]
	if n.Header.Thread != prompt.Header.Thread || !slices.Contains(n.Header.Refs, replyID) ||
		n.Header.Subject != "Buzz reply not confirmed" ||
		!slices.Contains(n.Header.Labels, "post-uncertain") || !slices.Contains(n.Header.Labels, "nostr:"+eventID) {
		t.Errorf("notice header = %+v; want the prompt's thread, refs %q, labels post-uncertain and nostr:<event>", n.Header, replyID)
	}
	wantBody := fmt.Sprintf("Your reply %s to the owner's Buzz message %s was not confirmed; it may still arrive.\n", replyID, prompt.Header.ID)
	if n.Body != wantBody {
		t.Errorf("notice body = %q; want only the delivery fact %q", n.Body, wantBody)
	}
	// The machine server replays a post of unknown outcome (fix-of #2281).
	if strings.Contains(n.Body, "never posted again") || strings.Contains(n.Body, "reach the owner now") {
		t.Errorf("notice says the post is never sent again, or asks to re-send at once: %q", n.Body)
	}
	// A message from buzz is an owner message: the mirror would take the
	// turn that answers the notice as answered in Buzz.
	if fromBuzz(b, n.Header.ID) {
		t.Errorf("notice %s counts as from buzz", n.Header.ID)
	}
	if lines := linesAbout(logged, eventID); len(lines) != 1 || !strings.Contains(lines[0], "uncertain") || !strings.Contains(lines[0], "outcome=unknown") {
		t.Fatalf("log lines about the event = %q; want one uncertain line with outcome=unknown", lines)
	}
	for _, unwanted := range []string{"private-sentinel", "\x1b", answer} {
		if strings.Contains(logged, unwanted) {
			t.Errorf("log contains %q: %q", unwanted, logged)
		}
	}
}

// A final reply the relay does not confirm, with no signed event to look up,
// is reported at once: the machine agent logs it once and tells the
// replying agent once, so the loss is not silent.
func TestUncertainFinalReplyIsLoggedAndTheAgentIsToldOnce(t *testing.T) {
	const answer = "private answer text"
	f, b, eventID, prompt, replyID, logged := uncertainTurn(t, answer, nil)
	logged += captureStderr(t, func() {
		for range 2 {
			f.s.sweepLateReplies(time.Now().Add(time.Hour))
		}
	})
	if got := f.posts(machineChanA, answer); got != 0 {
		t.Fatalf("answer posted %d times; want none", got)
	}
	checkUncertainNotice(t, f.s, b, logged, eventID, prompt, replyID, answer)
}

// The late-reply sweep logs and tells the same way, on its first post and
// on its retry of a post that was proved not sent. A post proved not sent
// is retried, so it gets one log line and no notice.
func TestUncertainLateReplyIsLoggedAndTheAgentIsToldOnce(t *testing.T) {
	for _, tc := range []struct {
		name         string
		notSentFirst bool
	}{
		{"first post", false},
		{"retry", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, b, eventID, prompt := timedOutPrompt(t)
			result := f.scriptPosts()
			const answer = "private late answer"
			replyID := replyAs(t, b.Root, prompt.Header.Thread, prompt.Header.ID, format.KindAnswer, answer)
			later := time.Now().Add(time.Hour)
			sweepTwice := func() {
				for range 2 {
					f.s.sweepLateReplies(later)
				}
			}
			if tc.notSentFirst {
				result.Store(notSentPost)
				logged := captureStderr(t, sweepTwice)
				checkFinalState(t, f.s, eventID, finalPostUnsent)
				if n := noticesOf(t, b); len(n) != 0 {
					t.Fatalf("a post proved not sent got notices: %+v", n)
				}
				if lines := linesAbout(logged, eventID); len(lines) != 1 || !strings.Contains(lines[0], "not sent") {
					t.Fatalf("log lines about the unsent post = %q; want one", lines)
				}
			}
			result.Store(unconfirmed)
			logged := captureStderr(t, sweepTwice)
			checkUncertainNotice(t, f.s, b, logged, eventID, prompt, replyID, answer)
		})
	}
}

// A notice that cannot be delivered, or whose claim cannot be read, is
// logged once. The post stays uncertain and is not posted again.
func TestUncertainNoticeThatCannotBeDeliveredIsLogged(t *testing.T) {
	f, _, eventID, _, _, logged := uncertainTurn(t, "answer", func(s *Agent, b binding.Binding, _ string) error {
		// A notice never creates the handle's inbox.
		return os.RemoveAll(filepath.Dir(fsq.AgentInboxNew(b.Root, b.Handle)))
	})
	checkFinalState(t, f.s, eventID, finalPostUncertain)
	if lines := linesAbout(logged, eventID); len(lines) != 2 || !strings.Contains(lines[1], "notice was not delivered") {
		t.Fatalf("log lines about the event = %q; want the uncertain line and one notice failure", lines)
	}
	if err := os.WriteFile(filepath.Join(f.s.eventDir(), eventID+".mailbox.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	logged = captureStderr(t, func() { f.s.reportUncertain(eventID, buzzop.Unknown) })
	if lines := linesAbout(logged, eventID); len(lines) != 1 || !strings.Contains(lines[0], "first-delivery claim") {
		t.Fatalf("log lines for an unreadable claim = %q; want one notice failure", lines)
	}
}

// Regression: the remote path logged every failed final post in postOnce,
// and now recordFinal logs it. A failed final post still gives one line.
func TestRemoteFailedFinalPostIsLoggedOnce(t *testing.T) {
	for _, tc := range []struct {
		result *buzzop.Result
		state  finalPost
		want   string
	}{
		{unconfirmed, finalPostUncertain, "outcome=unknown"},
		{notSentPost, finalPostUnsent, "cause=send_failed"},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			result := &atomic.Pointer[buzzop.Result]{}
			result.Store(tc.result)
			s := &Agent{stateDir: t.TempDir(), posts: scriptedPosts{result: result}}
			eventID := strings.Repeat("b", 64)
			logged := captureStderr(t, func() {
				s.postOnce(eventID, postFinal, []byte(time.Now().UTC().Format(time.RFC3339Nano)+"\n"), machineChanA, "private answer")
			})
			checkFinalState(t, s, eventID, tc.state)
			if lines := linesAbout(logged, eventID); len(lines) != 1 || !strings.Contains(lines[0], tc.want) || strings.Contains(logged, "private") {
				t.Fatalf("log = %q; want one line with %s and no private text", logged, tc.want)
			}
		})
	}
}

// recordFinal logs and reports only the call that records the state: a
// second record of the same state is silent.
func TestRecordFinalLogsOnlyTheFirstRecord(t *testing.T) {
	s := &Agent{stateDir: t.TempDir()}
	eventID := strings.Repeat("c", 64)
	err := resultError(*unconfirmed)
	var report [2]buzzop.Outcome
	logged := captureStderr(t, func() {
		for i := range report {
			_, report[i] = s.recordFinal(eventID, "error: "+err.Error(), err)
		}
	})
	if report != [2]buzzop.Outcome{buzzop.Unknown, ""} || len(linesAbout(logged, eventID)) != 1 {
		t.Fatalf("report = %q, log = %q; want only the first call to report and log", report, logged)
	}
}
