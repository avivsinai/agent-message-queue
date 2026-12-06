package followup

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// sendRequest writes alice's todo to bob, sent at sent with refs, into
// alice's outbox/sent as a send does, and returns its header.
func sendRequest(t *testing.T, root *fsq.DeliveryRoot, sent time.Time, replyTo string, refs []string) format.Header {
	t.Helper()
	id, err := format.NewMessageID(sent)
	if err != nil {
		t.Fatal(err)
	}
	msg := format.Message{Header: format.Header{
		Schema: 1, ID: id, From: "alice", To: []string{"bob"}, Thread: "p2p/alice__bob", Subject: "Review the parser",
		Created: sent.Format(time.RFC3339Nano), Refs: refs, Kind: format.KindTodo, ReplyTo: replyTo,
	}, Body: "please"}
	if _, err := root.WriteFileAtomic(fsq.MailboxRootRelativePath("alice", fsq.MailboxOutboxSent), id+".md", marshal(t, msg), 0o600); err != nil {
		t.Fatal(err)
	}
	return msg.Header
}

// armNews arms the news timer for the request.
func armNews(t *testing.T, root *fsq.DeliveryRoot, request format.Header, sent time.Time, after time.Duration) Timer {
	t.Helper()
	timer, err := NewNews(request.ID, "bob", request.Thread, request.Subject, request.Kind, sent, after)
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(root, "alice", timer); err != nil {
		t.Fatal(err)
	}
	return timer
}

// deliverToAlice puts a message from `from` that refers to the request into
// alice's inbox, one minute after the request.
func deliverToAlice(t *testing.T, root *fsq.DeliveryRoot, request format.Header, from, kind string, labels []string, replyTo string) {
	t.Helper()
	at := mustCreated(t, request).Add(time.Minute)
	id, err := format.NewMessageID(at)
	if err != nil {
		t.Fatal(err)
	}
	msg := format.Message{Header: format.Header{
		Schema: 1, ID: id, From: from, To: []string{"alice"}, Thread: request.Thread,
		Created: at.Format(time.RFC3339Nano), Refs: append(slices.Clone(request.Refs), request.ID), Kind: kind, Labels: labels, ReplyTo: replyTo,
	}, Body: "ok"}
	if _, err := fsq.DeliverToInbox(root, "alice", id+".md", marshal(t, msg)); err != nil {
		t.Fatal(err)
	}
}

func mustCreated(t *testing.T, h format.Header) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, h.Created)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func noticeLabels(t *testing.T, base, noticeID string) []string {
	t.Helper()
	h, err := format.ReadHeaderFile(filepath.Join(fsq.AgentInboxNew(base, "alice"), noticeID+".md"))
	if err != nil {
		t.Fatalf("notice %s: %v", noticeID, err)
	}
	return h.Labels
}

// Observed: a worker read three orders and sent nothing for 8 hours; only the
// completion follow-up could report it.
func TestPromoteNewsTimerNoticesASilentRecipientOnce(t *testing.T) {
	base, root := openTestRoot(t)
	sent := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	request := sendRequest(t, root, sent, "", nil)
	timer := armNews(t, root, request, sent, 20*time.Minute)

	if err := Promote(root, "alice", sent.Add(21*time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	if names := inboxNames(t, base); !slices.Equal(names, []string{timer.NoticeID + ".md"}) {
		t.Fatalf("inbox = %v, want the one news notice", names)
	}
	msg, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(base, "alice"), timer.NoticeID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(msg.Header.Labels, []string{Label, NewsLabel}) || !slices.Equal(msg.Header.Refs, []string{request.ID}) {
		t.Fatalf("notice header = %+v", msg.Header)
	}
	if want := "No reply seen from bob about \"Review the parser\" since it was sent 20m ago.\n\namq trace " + request.ID + " --follow\n"; msg.Body != want {
		t.Fatalf("notice body = %q, want %q", msg.Body, want)
	}
	if timers, err := List(root, "alice"); err != nil || len(timers) != 0 {
		t.Fatalf("timers after the notice = %v (err %v), want none", timers, err)
	}
	if err := Promote(root, "alice", sent.Add(time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	if names := inboxNames(t, base); len(names) != 1 {
		t.Fatalf("a second pass left %v, want the one notice", names)
	}
}

func TestPromoteNewsAndCompletionTimers(t *testing.T) {
	sent := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	type step struct {
		at   time.Duration
		want []string // labels of the notices in the inbox after this pass, in due order
		left int      // timers left
	}
	for _, tc := range []struct {
		name       string
		news       time.Duration
		completion time.Duration
		legacy     bool
		arrange    func(t *testing.T, root *fsq.DeliveryRoot, request format.Header)
		steps      []step
	}{
		{name: "progress from the recipient ends the news clock", news: 20 * time.Minute,
			arrange: func(t *testing.T, root *fsq.DeliveryRoot, r format.Header) {
				deliverToAlice(t, root, r, "bob", format.KindStatus, nil, "")
			}, steps: []step{{21 * time.Minute, nil, 0}}},
		{name: "a question from the recipient ends the news clock", news: 20 * time.Minute,
			arrange: func(t *testing.T, root *fsq.DeliveryRoot, r format.Header) {
				deliverToAlice(t, root, r, "bob", format.KindQuestion, nil, "")
			}, steps: []step{{21 * time.Minute, nil, 0}}},
		{name: "the closing reply ends the news clock", news: 20 * time.Minute,
			arrange: func(t *testing.T, root *fsq.DeliveryRoot, r format.Header) {
				deliverToAlice(t, root, r, "bob", format.KindStatus, []string{"done"}, "")
			}, steps: []step{{21 * time.Minute, nil, 0}}},
		{name: "a reply from another handle does not end it", news: 20 * time.Minute,
			arrange: func(t *testing.T, root *fsq.DeliveryRoot, r format.Header) {
				deliverToAlice(t, root, r, "carol", format.KindStatus, nil, "")
			}, steps: []step{{21 * time.Minute, []string{NewsLabel}, 0}}},
		// The mixed-timer review found a news notice after the sender withdrew the work.
		{name: "requester withdrawal ends the news clock", news: 20 * time.Minute,
			arrange: func(t *testing.T, root *fsq.DeliveryRoot, r format.Header) {
				timer := Timer{RequestID: r.ID, Thread: r.Thread, Sent: mustCreated(t, r)}
				msg := testMessage(t, timer, "alice", "bob", format.KindDecision, []string{"withdrawn"})
				if _, err := root.WriteFileAtomic(fsq.MailboxRootRelativePath("alice", fsq.MailboxOutboxSent), msg.Header.ID+".md", marshal(t, msg), 0o600); err != nil {
					t.Fatal(err)
				}
			}, steps: []step{{21 * time.Minute, nil, 0}}},
		{name: "news at 10m comes first and the completion timer stays", news: 10 * time.Minute, completion: time.Hour,
			steps: []step{{10 * time.Minute, []string{NewsLabel}, 1}}},
		{name: "completion at 5m and news at 10m both come once", news: 10 * time.Minute, completion: 5 * time.Minute,
			steps: []step{
				{5 * time.Minute, []string{Label}, 1},
				{10 * time.Minute, []string{Label, NewsLabel}, 0},
				{time.Hour, []string{Label, NewsLabel}, 0},
			}},
		{name: "a timer with no kind is a completion timer", completion: 20 * time.Minute, legacy: true,
			arrange: func(t *testing.T, root *fsq.DeliveryRoot, r format.Header) {
				deliverToAlice(t, root, r, "bob", format.KindStatus, nil, "")
			}, steps: []step{{21 * time.Minute, []string{Label}, 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, root := openTestRoot(t)
			request := sendRequest(t, root, sent, "", nil)
			var notices []Timer
			if tc.completion > 0 {
				timer, err := New(request.ID, "bob", request.Thread, request.Subject, request.Kind, sent, tc.completion)
				if err != nil {
					t.Fatal(err)
				}
				if tc.legacy {
					// The record an earlier release wrote: no kind field.
					raw := `{"schema":1,"request_id":"` + request.ID + `","to":"bob","thread":"p2p/alice__bob","request_kind":"todo","sent":"` +
						timer.Sent.Format(time.RFC3339Nano) + `","due":"` + timer.Due.Format(time.RFC3339Nano) + `","notice_id":"` + timer.NoticeID + `"}` + "\n"
					if err := root.EnsureAgentDir("alice", fsq.MailboxFollowUps); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(fsq.AgentFollowUps(base, "alice"), request.ID+".json"), []byte(raw), 0o600); err != nil {
						t.Fatal(err)
					}
				} else if err := Write(root, "alice", timer); err != nil {
					t.Fatal(err)
				}
				notices = append(notices, timer)
			}
			if tc.news > 0 {
				notices = append(notices, armNews(t, root, request, sent, tc.news))
			}
			if tc.arrange != nil {
				tc.arrange(t, root, request)
			}
			for _, s := range tc.steps {
				if err := Promote(root, "alice", sent.Add(s.at), nil); err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, n := range notices {
					if _, err := os.Stat(filepath.Join(fsq.AgentInboxNew(base, "alice"), n.NoticeID+".md")); err == nil {
						labels := noticeLabels(t, base, n.NoticeID)
						got = append(got, labels[len(labels)-1])
					}
				}
				if !slices.Equal(got, s.want) {
					t.Fatalf("at %s the notices are %v, want %v", s.at, got, s.want)
				}
				if timers, err := List(root, "alice"); err != nil || len(timers) != s.left {
					t.Fatalf("at %s the timers are %v (err %v), want %d", s.at, timers, err, s.left)
				}
			}
		})
	}
}

// agent-message-queue-bq5j: another session or project is not this news target.
func TestNewsSettlementMatchesTargetRouting(t *testing.T) {
	sent := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	requestID := "2026-12-06T12-00-00.000Z_pid1_00000000"
	for _, tc := range []struct {
		name          string
		session       string
		replyProject  string
		fromProject   string
		targetSession string
		targetProject string
		reply         bool
		want          bool
	}{
		{name: "another session local clock", session: "other"},
		{name: "another project local clock", fromProject: "other"},
		{name: "another session routed clock", session: "other", targetSession: "target", targetProject: "peer"},
		{name: "another project routed clock", session: "target", replyProject: "other", fromProject: "peer", targetSession: "target", targetProject: "peer"},
		{name: "matching target", session: "target", fromProject: "peer", targetSession: "target", targetProject: "peer", want: true},
		{name: "foreign sender referenced reply", session: "other", reply: true, want: true},
		{name: "unreferenced base-root news", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := format.Header{
				ID: "2026-12-06T12-01-00.000Z_pid1_00000001", From: "bob",
				Created: sent.Add(time.Minute).Format(time.RFC3339Nano), ReplyTo: "bob@" + tc.session,
				ReplyProject: tc.replyProject, FromProject: tc.fromProject,
			}
			if tc.reply {
				h.Refs = []string{requestID}
			}
			box := mailbox{inbox: []format.Header{h}}
			timer := Timer{Kind: KindNews, RequestID: requestID, To: "bob", Sent: sent,
				TargetSession: tc.targetSession, TargetProject: tc.targetProject}
			if got := box.settles(timer); got != tc.want {
				t.Fatalf("settles = %v, want %v", got, tc.want)
			}
		})
	}
}

// The first-news review found false notices for bridged and routed senders
// and for missing sent copies; the first use in the field found one for a
// report that referenced another request.
func TestPromoteNewsFromRecipient(t *testing.T) {
	sent := time.Date(2026, 11, 23, 9, 0, 0, 500000, time.UTC)
	for _, tc := range []struct {
		name        string
		from        string
		project     string
		missingCopy bool
		second      bool
		continues   bool
		noRefs      bool
		otherRef    bool
		before      bool
		wantFirst   bool
	}{
		{name: "bridged sender", from: "host/bob"},
		{name: "sender names its own project", from: "bob", project: "canonical-build"},
		{name: "missing sent copy", from: "bob", missingCopy: true},
		// Observed on the lead's seat: the builder reported twice through a
		// hand-off notice that referenced its original order, and the news
		// clock of the lead's later request for the same work still fired.
		{name: "a report that references another request ends the clock", from: "bob", otherRef: true},
		{name: "a reply to a later request ends the earlier clock too", from: "bob", second: true},
		{name: "unreferenced news ends both clocks", from: "bob", second: true, noRefs: true},
		{name: "a message created before the request is no news", from: "bob", noRefs: true, before: true, wantFirst: true},
		{name: "a report on other work created before the request is no news", from: "bob", otherRef: true, before: true, wantFirst: true},
		{name: "a reply to a continued request ends both clocks", from: "bob", second: true, continues: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, root := openTestRoot(t)
			var sourceRoute, replyRoute string
			if tc.project != "" {
				sourceRoute, replyRoute = "alice@lead", "bob@build"
			}
			first := sendRequest(t, root, sent, sourceRoute, nil)
			firstTimer := armNews(t, root, first, sent, time.Hour)
			if tc.missingCopy {
				if err := root.Remove(filepath.Join(fsq.MailboxRootRelativePath("alice", fsq.MailboxOutboxSent), first.ID+".md")); err != nil {
					t.Fatal(err)
				}
			}
			target := first
			var secondTimer Timer
			if tc.second {
				var refs []string
				if tc.continues {
					refs = []string{first.ID}
				}
				next := sent.Add(time.Minute)
				target = sendRequest(t, root, next, "", refs)
				secondTimer = armNews(t, root, target, next, time.Hour)
			}
			at := sent.Add(2 * time.Minute)
			if tc.before {
				at = sent.Add(-time.Nanosecond)
			}
			var refs []string
			if !tc.noRefs {
				refs = []string{target.ID}
			}
			if tc.otherRef {
				refs = []string{"2026-11-22T08-00-00.000Z_pid1_00000000"}
			}
			id, err := format.NewMessageID(at)
			if err != nil {
				t.Fatal(err)
			}
			msg := format.Message{Header: format.Header{
				Schema: 1, ID: id, From: tc.from, To: []string{"alice"},
				Thread: first.Thread, Created: at.Format(time.RFC3339Nano),
				FromProject: tc.project, ReplyTo: replyRoute, Refs: refs, Kind: format.KindStatus,
			}, Body: "progress"}
			if _, err := fsq.DeliverToInbox(root, "alice", id+".md", marshal(t, msg)); err != nil {
				t.Fatal(err)
			}
			if err := Promote(root, "alice", sent.Add(2*time.Hour), nil); err != nil {
				t.Fatal(err)
			}
			names := inboxNames(t, base)
			if got := slices.Contains(names, firstTimer.NoticeID+".md"); got != tc.wantFirst {
				t.Errorf("first notice present = %v, want %v", got, tc.wantFirst)
			}
			if tc.second && slices.Contains(names, secondTimer.NoticeID+".md") {
				t.Error("unexpected second notice")
			}
		})
	}
}
