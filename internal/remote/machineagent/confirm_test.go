package machineagent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/relay/relaytest"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
)

// ackLostPosts sends through Transport. While lost is set, an accepted send
// is reported as unconfirmed, as when the relay stored the event but its OK
// never came back.
type ackLostPosts struct {
	Transport
	lost *atomic.Bool
}

func (p ackLostPosts) Send(ctx context.Context, m buzzop.Message) buzzop.Result {
	r := p.Transport.Send(ctx, m)
	if p.lost.Load() && r.Outcome == buzzop.Accepted {
		r.Outcome, r.Reason = unconfirmed.Outcome, unconfirmed.Reason
	}
	return r
}

// relayProbe counts the Lookup calls made through Transport. lookupErr,
// when set, fails every Lookup.
type relayProbe struct {
	Transport
	lookups   atomic.Int32
	lookupErr error
}

func (p *relayProbe) Lookup(ctx context.Context, eventID string) (bool, error) {
	p.lookups.Add(1)
	if p.lookupErr != nil {
		return false, p.lookupErr
	}
	return p.Transport.Lookup(ctx, eventID)
}

// lostReply is a mailbox fixture whose relay reads go through probe.
type lostReply struct {
	f     *standaloneFixture
	b     binding.Binding
	relay *relaytest.Relay
	probe *relayProbe
}

func newLostReply(t *testing.T) *lostReply {
	t.Helper()
	var r *relaytest.Relay
	f, b := mailboxRoute(t, func(lr *relaytest.Relay) { r = lr })
	probe := &relayProbe{Transport: f.s.direct}
	f.s.direct = probe
	return &lostReply{f: f, b: b, relay: r, probe: probe}
}

// loseAcks makes the agent's posts report unconfirmed once the returned
// func runs, while the relay still stores them.
func (l *lostReply) loseAcks() func(string) {
	lost := &atomic.Bool{}
	l.f.s.posts = boundedPosts{s: l.f.s, t: ackLostPosts{Transport: l.probe.Transport, lost: lost}}
	return func(string) { lost.Store(true) }
}

// dropPost makes the relay drop the agent's next channel message before it
// stores it, and close the connection.
func (l *lostReply) dropPost(string) { l.relay.DropKind.Store(9) }

// reconnect gives the agent a new relay connection on the same outbox, as
// after the relay dropped the old one.
func (l *lostReply) reconnect() {
	l.probe.Transport = l.f.reconnect()
	l.f.s.direct = l.probe
}

// sweep runs n late-reply passes at after past now and returns what they
// logged.
func (l *lostReply) sweep(t *testing.T, after time.Duration, n int) string {
	t.Helper()
	return captureStderr(t, func() {
		for range n {
			l.f.s.sweepLateReplies(time.Now().Add(after))
		}
	})
}

// checkSentOnce fails the test unless the relay saw answer once: the sweep
// never sends it again (the machine server is the one replayer).
func (l *lostReply) checkSentOnce(t *testing.T, answer string) {
	t.Helper()
	n := 0
	for _, evt := range l.relay.Attempts() {
		if evt.Content == answer {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("relay attempts of the answer = %d; want 1: the sweep must not send it", n)
	}
}

// The relay stored the reply but its OK was lost. The lookup finds the
// event: the post is accepted, with no notice, and the owner sees it once.
func TestUnconfirmedReplyThatTheRelayHoldsIsAccepted(t *testing.T) {
	l := newLostReply(t)
	const answer = "private held answer"
	eventID, _, _ := runOwnerTurn(t, l.f, l.b, answer, l.loseAcks())
	checkFinalState(t, l.f.s, eventID, finalPostUncertain)
	logged := l.sweep(t, time.Minute, 2)
	checkFinalState(t, l.f.s, eventID, finalPostAccepted)
	l.checkSentOnce(t, answer)
	if got := l.f.posts(machineChanA, answer); got != 1 {
		t.Fatalf("answer stored %d times; want 1", got)
	}
	if n := noticesOf(t, l.b); len(n) != 0 {
		t.Fatalf("notices = %+v; want none", n)
	}
	if lines := linesAbout(logged, eventID); len(lines) != 1 || !strings.Contains(lines[0], "found on the relay") {
		t.Fatalf("log lines about the event = %q; want one found line", lines)
	}
}

// A reply the relay does not hold, or one the sweep cannot look up, waits
// for the machine server to send it again: one line per pass, with no relay
// text, no notice and no send. Past the window the agent is told once.
func TestUnconfirmedReplyWaitsThenTellsTheAgentOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lose      func(*lostReply) func(string)
		lookupErr error
		line      string
	}{
		{"not on the relay", func(l *lostReply) func(string) { return l.dropPost }, nil, "not on the relay yet"},
		// The cause is a class: the relay's own text stays out of the log.
		{"lookup fails", (*lostReply).loseAcks, errors.New(privateReason), "lookup of event"},
		{"lookup fails, read", (*lostReply).loseAcks, errors.New(privateReason), "failed (cause=read_failed)"},
		{"lookup fails, offline", (*lostReply).loseAcks, buzzop.ErrNoConnection, "failed (cause=no_connection)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLostReply(t)
			l.probe.lookupErr = tc.lookupErr
			const answer = "private answer"
			eventID, _, replyID := runOwnerTurn(t, l.f, l.b, answer, tc.lose(l))
			l.reconnect()
			logged := l.sweep(t, time.Minute, 2)
			if lines := linesAbout(logged, eventID); len(lines) != 2 || !strings.Contains(lines[0], tc.line) {
				t.Fatalf("log lines about the event = %q; want one %q line per pass", lines, tc.line)
			}
			if n := noticesOf(t, l.b); len(n) != 0 {
				t.Fatalf("notices inside the window = %+v; want none", n)
			}
			logged += l.sweep(t, confirmWindow+time.Minute, 2)
			l.f.s.tellUnconfirmed(eventID, buzzop.Unknown, "a second report")
			checkFinalState(t, l.f.s, eventID, finalPostUncertain)
			l.checkSentOnce(t, answer)
			if n := noticesOf(t, l.b); len(n) != 1 || n[0].Header.Refs[0] != replyID {
				t.Fatalf("notices after the window = %+v; want one about %s, also after a second report", n, replyID)
			}
			if strings.Contains(logged, "private") {
				t.Fatalf("log copies the answer or the relay's error text: %q", logged)
			}
		})
	}
}

// A post the relay refused is not sent again by anyone: no lookup, and the
// agent is told at once, once.
func TestRefusedReplyIsReportedAtOnce(t *testing.T) {
	l := newLostReply(t)
	eventID, prompt, replyID := runOwnerTurn(t, l.f, l.b, "answer", func(string) { l.relay.RejectKind.Store(9) })
	checkFinalState(t, l.f.s, eventID, finalPostUncertain)
	n := noticesOf(t, l.b)
	if len(n) != 1 {
		t.Fatalf("notices after the turn = %d; want one at once", len(n))
	}
	// A refused post is not sent again: the notice states only that fact.
	if n[0].Header.Subject != "Buzz reply refused" {
		t.Fatalf("notice subject = %q; want Buzz reply refused", n[0].Header.Subject)
	}
	wantBody := fmt.Sprintf("Your reply %s to the owner's Buzz message %s was refused by the relay; it will not arrive.\n", replyID, prompt.Header.ID)
	if n[0].Body != wantBody {
		t.Fatalf("notice body = %q; want only the delivery fact %q", n[0].Body, wantBody)
	}
	l.sweep(t, time.Minute, 2)
	l.f.s.tellUnconfirmed(eventID, buzzop.Rejected, "a second report")
	if got := l.probe.lookups.Load(); got != 0 {
		t.Fatalf("lookups = %d; want none for a refused post", got)
	}
	if n := noticesOf(t, l.b); len(n) != 1 {
		t.Fatalf("notices after the sweep = %d; want still one", len(n))
	}
}

// After a restart the sweep finds an uncertain marker with no reported
// marker. A marker of this build whose report did not run is reported once,
// with the recorded outcome; a damaged one is reported once as unknown. A
// timestamp line from an older build is left alone: its post has no event
// id to look up.
func TestUnreportedUncertainMarkerAfterARestart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker func(json []byte) []byte
		fate   string
	}{
		{"report did not run", func(json []byte) []byte { return json }, "refused by the relay; it will not arrive."},
		{"damaged", func([]byte) []byte { return []byte("{") }, "not confirmed; it may still arrive."},
		{"older build", func([]byte) []byte { return timestampLine() }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLostReply(t)
			eventID, prompt, replyID := runOwnerTurn(t, l.f, l.b, "answer", func(string) { l.relay.RejectKind.Store(9) })
			// The state a crash right after recordFinal leaves: the marker,
			// with no report and no notice.
			path := l.f.s.finalStatePath(eventID, finalPostUncertain)
			recorded, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, tc.marker(recorded), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(l.f.s.finalStatePath(eventID, finalPostReported)); err != nil {
				t.Fatal(err)
			}
			told := map[string]bool{} // the turn's own notice, before the "crash"
			for _, m := range noticesOf(t, l.b) {
				told[m.Header.ID] = true
			}
			l.sweep(t, time.Minute, 2)
			n := slices.DeleteFunc(noticesOf(t, l.b), func(m format.Message) bool { return told[m.Header.ID] })
			wantNotices := 0
			if tc.fate != "" {
				wantNotices = 1
			}
			if len(n) != wantNotices {
				t.Fatalf("new notices = %d; want %d", len(n), wantNotices)
			}
			for _, m := range n {
				wantBody := fmt.Sprintf("Your reply %s to the owner's Buzz message %s was %s\n", replyID, prompt.Header.ID, tc.fate)
				if m.Body != wantBody {
					t.Fatalf("notice body = %q; want only the delivery fact %q", m.Body, wantBody)
				}
			}
			if got := l.probe.lookups.Load(); got != 0 {
				t.Fatalf("lookups = %d; want none without a signed event", got)
			}
		})
	}
}

// An uncertain post stays in the sweep past the 24 h claim horizon, so a
// late reply posted near the horizon still gets its notice. uncertainHorizon
// bounds it, so a post whose report cannot be recorded does not stay forever.
func TestUnconfirmedReplyPastTheHorizon(t *testing.T) {
	for _, tc := range []struct {
		name    string
		after   time.Duration
		notices int
	}{
		{"is still told", lateReplyHorizon + confirmWindow, 1},
		{"leaves the sweep at its own horizon", uncertainHorizon + time.Minute, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLostReply(t)
			eventID, _, _ := runOwnerTurn(t, l.f, l.b, "answer", l.dropPost)
			l.reconnect()
			l.sweep(t, tc.after, 2)
			checkFinalState(t, l.f.s, eventID, finalPostUncertain)
			if n := noticesOf(t, l.b); len(n) != tc.notices {
				t.Fatalf("notices = %d; want %d", len(n), tc.notices)
			}
		})
	}
}
