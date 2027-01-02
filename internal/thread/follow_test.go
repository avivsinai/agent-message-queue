package thread

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

var followTestTime = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

type followCase struct {
	entries  []Entry
	controls []FollowControl
	coverage FollowCoverage
	cutoff   time.Time
}

type wantFollow struct {
	record string
	target string
	state  FollowState
	result string
	end    string
}

func TestFollows(t *testing.T) {
	open := followMessage("ask", "user@demo", []string{"builder@demo"}, format.KindQuestion, 1)
	firstDone := followMessage("done-1", "builder@demo", []string{"user@demo"}, format.KindStatus, 2, "ask")
	firstDone.Labels = []string{"done"}
	secondAsk := followMessage("ask-two", "user@demo", []string{"one@demo", "two@demo"}, format.KindQuestion, 1)
	oneDone := followMessage("one-done", "one@demo", []string{"user@demo"}, format.KindStatus, 2, "ask-two")
	oneDone.Labels = []string{"done"}
	twoDone := followMessage("two-done", "two@demo", []string{"user@demo"}, format.KindStatus, 3, "ask-two")
	twoDone.Labels = []string{"done"}
	oldReview := followMessage("review-old", "user@demo", []string{"builder@demo"}, format.KindReviewRequest, 1)
	newReview := followMessage("review-new", "user@demo", []string{"builder@demo"}, format.KindReviewRequest, 2)
	oldReview.Context = map[string]any{"handoff": map[string]any{"request": "root-request"}}
	newReview.Context = map[string]any{"handoff": map[string]any{"request": "root-request"}}
	newDone := followMessage("new-done", "builder@demo", []string{"user@demo"}, format.KindStatus, 3, "review-new")
	newDone.Labels = []string{"done"}
	routed := followMessage("routed", "user@demo", []string{"builder@remote"}, format.KindReviewRequest, 1)
	routedDone := followMessage("routed-done", "builder@remote", []string{"user@demo"}, format.KindStatus, 2, "routed")
	routedDone.Labels = []string{"done"}
	promise := followControl("promise", "builder@demo", map[string]any{"for": "user", "subject": "the release"}, 1)
	promiseDone := followMessage("promise-done", "builder@demo", []string{"user"}, format.KindStatus, 2, "promise")
	promiseDone.Labels = []string{"done"}

	tests := []struct {
		name string
		make func() followCase
		want []wantFollow
	}{
		{
			name: "following",
			make: func() followCase {
				return followCase{entries: []Entry{open}, controls: []FollowControl{requestFollow("follow", "ask", 2)}}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowFollowing}},
		},
		{
			name: "result",
			make: func() followCase {
				return followCase{entries: []Entry{open, firstDone}, controls: []FollowControl{requestFollow("follow", "ask", 3)}}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowResult, result: "done-1"}},
		},
		{
			name: "two recipients wait for both",
			make: func() followCase {
				return followCase{entries: []Entry{secondAsk, oneDone}, controls: []FollowControl{requestFollow("follow", "ask-two", 4)}}
			},
			want: []wantFollow{{record: "follow", target: "ask-two", state: FollowFollowing}},
		},
		{
			name: "two recipients use last closing message",
			make: func() followCase {
				return followCase{entries: []Entry{secondAsk, twoDone, oneDone}, controls: []FollowControl{requestFollow("follow", "ask-two", 4)}}
			},
			want: []wantFollow{{record: "follow", target: "ask-two", state: FollowResult, result: "two-done"}},
		},
		{
			name: "replacement moves before result",
			make: func() followCase {
				return followCase{entries: []Entry{oldReview, newReview}, controls: []FollowControl{requestFollow("follow", "review-old", 4)}}
			},
			want: []wantFollow{{record: "follow", target: "review-new", state: FollowFollowing}},
		},
		{
			name: "replacement result belongs to successor",
			make: func() followCase {
				return followCase{entries: []Entry{oldReview, newReview, newDone}, controls: []FollowControl{requestFollow("follow", "review-old", 4)}}
			},
			want: []wantFollow{{record: "follow", target: "review-new", state: FollowResult, result: "new-done"}},
		},
		{
			name: "request to another computer",
			make: func() followCase {
				return followCase{entries: []Entry{routed, routedDone}, controls: []FollowControl{requestFollow("follow", "routed", 4)}}
			},
			want: []wantFollow{{record: "follow", target: "routed", state: FollowResult, result: "routed-done"}},
		},
		{
			name: "chat promise done",
			make: func() followCase {
				return followCase{controls: []FollowControl{promise, {Entry: promiseDone, Proof: ProofOK}}}
			},
			want: []wantFollow{{record: "promise", state: FollowResult, result: "promise-done"}},
		},
		{
			name: "request ignores unknown direct follow result",
			make: func() followCase {
				stray := followMessage("stray", "builder@demo", []string{"user"}, format.KindStatus, 3, "follow")
				stray.Labels = []string{"done"}
				return followCase{entries: []Entry{open, firstDone}, controls: []FollowControl{requestFollow("follow", "ask", 2), {Entry: stray, Proof: ProofUnknown}}}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowResult, result: "done-1"}},
		},
		{
			name: "subject ignores unknown result from another writer",
			make: func() followCase {
				other := followMessage("other-done", "other@demo", []string{"user"}, format.KindStatus, 2, "promise")
				other.Labels = []string{"done"}
				return followCase{controls: []FollowControl{promise, {Entry: other, Proof: ProofUnknown}, {Entry: promiseDone, Proof: ProofOK}}}
			},
			want: []wantFollow{{record: "promise", state: FollowResult, result: "promise-done"}},
		},
		{
			name: "subject fails closed on its writer's unknown result",
			make: func() followCase {
				unknown := promiseDone
				return followCase{controls: []FollowControl{promise, {Entry: unknown, Proof: ProofUnknown}}}
			},
			want: []wantFollow{{record: "promise", state: FollowCannotTell}},
		},
		{
			name: "unread intermediate replacement evidence cannot tell",
			make: func() followCase {
				return followCase{entries: []Entry{oldReview, newReview}, controls: []FollowControl{requestFollow("follow", "review-old", 4)}, coverage: FollowCoverage{Files: []string{"/virtual/review-old.json"}}}
			},
			want: []wantFollow{{record: "follow", target: "review-old", state: FollowCannotTell}},
		},
		{
			name: "subject result must be a direct reply",
			make: func() followCase {
				unrelated := promiseDone
				unrelated.Thread = "work/unrelated"
				return followCase{controls: []FollowControl{promise, {Entry: unrelated, Proof: ProofOK}}}
			},
			want: []wantFollow{{record: "promise", state: FollowFollowing}},
		},
		{
			name: "subject end goes to the promising agent",
			make: func() followCase {
				end := endFollow("end", "user", "promise", "", 2)
				end.Entry.To = []string{"builder"}
				end.Entry.Occurrences[0].Session = "demo"
				end.Entry.Occurrences[0].Path = "/demo/agents/user/outbox/sent/end.md"
				return followCase{controls: []FollowControl{promise, end}}
			},
			want: []wantFollow{{record: "promise", state: FollowEnded, end: "end"}},
		},
		{
			name: "agent cannot end",
			make: func() followCase {
				end := endFollow("false-end", "builder@demo", "follow", "", 3)
				return followCase{entries: []Entry{open}, controls: []FollowControl{requestFollow("follow", "ask", 2), end}}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowFollowing}},
		},
		{
			name: "valid end is final after evidence cleanup",
			make: func() followCase {
				return followCase{controls: []FollowControl{
					requestFollow("follow", "cleaned-request", 1),
					endFollow("end", "user", "follow", "cleaned-result", 2),
				}}
			},
			want: []wantFollow{{record: "follow", target: "cleaned-request", state: FollowEnded, end: "end"}},
		},
		{
			name: "copy conflict cannot tell",
			make: func() followCase {
				follow := requestFollow("follow", "ask", 2)
				follow.Proof = ProofUnknown
				return followCase{entries: []Entry{open, firstDone}, controls: []FollowControl{follow}}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowCannotTell}},
		},
		{
			name: "refused follow makes no row",
			make: func() followCase {
				follow := requestFollow("follow", "ask", 2)
				follow.Proof = ProofRefused
				return followCase{entries: []Entry{open}, controls: []FollowControl{follow}}
			},
			want: nil,
		},
		{
			name: "unrelated mailbox gap does not decide",
			make: func() followCase {
				return followCase{
					entries: []Entry{open}, controls: []FollowControl{requestFollow("follow", "ask", 2)},
					coverage: FollowCoverage{Mailboxes: []FollowMailbox{{Session: "other", Agent: "stranger", Dir: fsq.MailboxOutboxSent}}},
				}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowFollowing}},
		},
		{
			name: "target part mailbox gap cannot tell",
			make: func() followCase {
				return followCase{
					entries: []Entry{open}, controls: []FollowControl{requestFollow("follow", "ask", 2)},
					coverage: FollowCoverage{Mailboxes: []FollowMailbox{{Session: "demo", Agent: "builder", Dir: fsq.MailboxOutboxSent}}},
				}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowCannotTell}},
		},
		{
			name: "writer sent gap cannot tell",
			make: func() followCase {
				return followCase{
					entries: []Entry{open}, controls: []FollowControl{requestFollow("follow", "ask", 2)},
					coverage: FollowCoverage{Mailboxes: []FollowMailbox{{Agent: "user", Dir: fsq.MailboxOutboxSent}}},
				}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowCannotTell}},
		},
		{
			name: "target file gap cannot tell",
			make: func() followCase {
				return followCase{
					entries: []Entry{open}, controls: []FollowControl{requestFollow("follow", "ask", 2)},
					coverage: FollowCoverage{Files: []string{"/demo/agents/builder/inbox/new/ask.md"}},
				}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowCannotTell}},
		},
		{
			name: "unknown result file in target writer sent cannot tell",
			make: func() followCase {
				return followCase{
					entries: []Entry{open}, controls: []FollowControl{requestFollow("follow", "ask", 2)},
					coverage: FollowCoverage{Files: []string{"/demo/agents/builder/outbox/sent/unread-result.md"}},
				}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowCannotTell}},
		},
		{
			name: "unrelated file gap does not decide",
			make: func() followCase {
				return followCase{
					entries: []Entry{open}, controls: []FollowControl{requestFollow("follow", "ask", 2)},
					coverage: FollowCoverage{Files: []string{"/other/agents/stranger/outbox/sent/unrelated.md"}},
				}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowFollowing}},
		},
		{
			name: "no expiry and input order invariance",
			make: func() followCase {
				return followCase{entries: []Entry{open}, controls: []FollowControl{requestFollow("follow", "ask", 2)}, cutoff: followTestTime.Add(30 * 24 * time.Hour)}
			},
			want: []wantFollow{{record: "follow", target: "ask", state: FollowFollowing}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := test.make()
			assertFollowCase(t, input, test.want)
			input.entries = slices.Clone(input.entries)
			input.controls = slices.Clone(input.controls)
			slices.Reverse(input.entries)
			slices.Reverse(input.controls)
			assertFollowCase(t, input, test.want)
		})
	}
}

func assertFollowCase(t *testing.T, input followCase, want []wantFollow) {
	t.Helper()
	for _, control := range input.controls {
		if !slices.ContainsFunc(input.entries, func(entry Entry) bool { return entry.ID == control.Entry.ID }) {
			input.entries = append(input.entries, control.Entry)
		}
	}
	roots := []ScanRoot{{Root: "/base"}, {Session: "demo", Root: "/demo"}}
	reduction := ReduceObligations(roots, input.entries, input.cutoff, nil)
	controls := make(map[string]FollowControl, len(input.controls))
	for _, control := range input.controls {
		controls[control.Entry.ID] = control
	}
	got := Follows(reduction, input.entries, controls, input.coverage)
	if len(got) != len(want) {
		t.Fatalf("got %d follows %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i].Record.ID != want[i].record || got[i].Target != want[i].target || got[i].State != want[i].state {
			t.Errorf("follow %d = record %q target %q state %q, want %+v", i, got[i].Record.ID, got[i].Target, got[i].State, want[i])
		}
		if want[i].result == "" && got[i].Result != nil || want[i].result != "" && (got[i].Result == nil || got[i].Result.ID != want[i].result) {
			t.Errorf("follow %q result = %+v, want %q", got[i].Record.ID, got[i].Result, want[i].result)
		}
		if want[i].end == "" && got[i].End != nil || want[i].end != "" && (got[i].End == nil || got[i].End.ID != want[i].end) {
			t.Errorf("follow %q end = %+v, want %q", got[i].Record.ID, got[i].End, want[i].end)
		}
	}
}

func TestFollowRequestTitle(t *testing.T) {
	open := followMessage("ask", "user@demo", []string{"builder@demo"}, format.KindQuestion, 1)
	open.Subject = "Deploy the fix"
	open.Body = "Deploy build 42 and verify it"
	control := requestFollow("follow", "ask", 2)
	rows := Follows(ReduceObligations([]ScanRoot{{Root: "/base"}, {Session: "demo", Root: "/demo"}}, []Entry{open}, time.Time{}, nil), []Entry{open}, map[string]FollowControl{control.Entry.ID: control}, FollowCoverage{})
	if len(rows) != 1 || rows[0].Request == nil || rows[0].Request.ID != open.ID || rows[0].Title() != open.Subject {
		t.Fatalf("request projection = %+v", rows)
	}
	fallback := Follow{Target: "ask", Request: &Entry{Body: "First line\nSecond line"}}
	if got := fallback.Title(); got != "First line" {
		t.Fatalf("body fallback title = %q", got)
	}
	fallback.Request.Body = ""
	if got := fallback.Title(); got != "Request ask" {
		t.Fatalf("id fallback title = %q", got)
	}
	missing := Follow{Target: "gone", RequestSubject: "Deploy the fix", Record: Entry{Subject: "Tell me when done"}}
	if got := missing.Title(); got != "Deploy the fix" {
		t.Fatalf("missing-evidence snapshot title = %q", got)
	}
}

func requestFollow(id, target string, second int) FollowControl {
	return followControl(id, "user", map[string]any{"for": "user", "target": target}, second)
}

func followControl(id, from string, context map[string]any, second int) FollowControl {
	entry := followMessage(id, from, []string{"user"}, format.KindStatus, second)
	entry.Notify = format.NotifyPassive
	entry.Labels = []string{"pinned"}
	entry.Context = map[string]any{"follow": context}
	return FollowControl{Entry: entry, Proof: ProofOK}
}

func endFollow(id, from, followID, result string, second int) FollowControl {
	context := map[string]any{"end": followID}
	if result != "" {
		context["result"] = result
	}
	return followControl(id, from, context, second)
}

func followMessage(id, from string, to []string, kind string, second int, refs ...string) Entry {
	at := followTestTime.Add(time.Duration(second) * time.Second)
	fromHandle, fromSession := from, ""
	if handle, session, ok := strings.Cut(from, "@"); ok {
		fromHandle, fromSession = handle, session
	}
	entry := Entry{
		ID: id, From: fromHandle, Kind: kind, Refs: refs,
		Thread: "p2p/test", Created: at.Format(time.RFC3339Nano), RawTime: at,
		Occurrences: []Occurrence{{
			Session: fromSession, Agent: fromHandle, Dir: fsq.MailboxOutboxSent,
			Path: fmt.Sprintf("/%s/agents/%s/outbox/sent/%s.md", followRoot(fromSession), fromHandle, id),
		}},
	}
	if fromSession != "" {
		entry.ReplyTo = from
	}
	if fromSession == "remote" {
		entry.Occurrences = nil
	}
	for _, recipient := range to {
		handle, session := recipient, fromSession
		if h, s, ok := strings.Cut(recipient, "@"); ok {
			handle, session = h, s
		}
		if recipient == "user" {
			session = ""
		}
		entry.To = append(entry.To, handle)
		if session == "remote" {
			continue
		}
		entry.Occurrences = append(entry.Occurrences, Occurrence{
			Session: session, Agent: handle, Dir: fsq.MailboxInboxCur,
			Path: fmt.Sprintf("/%s/agents/%s/inbox/cur/%s.md", followRoot(session), handle, id),
		})
	}
	return entry
}

func followRoot(session string) string {
	if session == "" {
		return "base"
	}
	return session
}
