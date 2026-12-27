package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// newReviewAnswerFixture is a served board whose one Inbox card is a review
// request the real CLI sent from the source session to the owner.
func newReviewAnswerFixture(t *testing.T) *answerFixture {
	t.Helper()
	return newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "review_request")
}

// reviewReplies are the review answers in the requester's mailbox.
func reviewReplies(t *testing.T, f *answerFixture) []thread.Entry {
	t.Helper()
	entries, err := thread.Collect(f.rootDir, "publish", []string{"asker"}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(entries, func(e thread.Entry) bool { return e.Kind != format.KindReviewResponse })
}

// copiedReviewFlag is the value of flag in the card's copied answer command.
func copiedReviewFlag(t *testing.T, f *answerFixture, flag string) string {
	t.Helper()
	for _, item := range f.model.Inbox.Items {
		if !strings.HasSuffix(item.ID, "#"+f.opener) {
			continue
		}
		for _, a := range item.Answer {
			if !strings.HasPrefix(a.Label, "complete: ") {
				continue
			}
			if i := slices.Index(a.Argv, flag); i >= 0 && i+1 < len(a.Argv) {
				return a.Argv[i+1]
			}
		}
	}
	t.Fatalf("the review card has no copied answer with %s: %+v", flag, f.model.Inbox.Items)
	return ""
}

// A page answer to a review request runs the card's copied answer command:
// one review_response lands in the requester's mailbox, in the thread and
// with the refs the copied command names, carrying the words the page chose.
func TestPageReviewAnswerLandsAsTheCopiedReviewResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, request, body string }{
		{"approve", `{"action":"answer","item":"$ITEM","option":"Approve"}`, "Go\nApproved."},
		{"request changes", `{"action":"answer","item":"$ITEM","option":"Request changes","text":"Add a test for the empty list."}`, "Changes requested\nAdd a test for the empty list."},
		{"own words", `{"action":"answer","item":"$ITEM","text":"Merge after CI."}`, "Merge after CI."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReviewAnswerFixture(t)
			threadID, refs := copiedReviewFlag(t, f, "--thread"), copiedReviewFlag(t, f, "--refs")
			w := f.serve(f.request(tc.request))
			var result board.AnswerResult
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 {
				t.Fatalf("answer status %d: %s", w.Code, w.Body.String())
			}
			replies := reviewReplies(t, f)
			if len(replies) != 1 {
				t.Fatalf("delivered %d review answers, want 1", len(replies))
			}
			e := replies[0]
			if result.Recipient != "asker" || result.ID != e.ID || e.From != thread.HumanHandle || !slices.Equal(e.To, []string{"asker"}) {
				t.Fatalf("result %+v, delivered %+v", result, e)
			}
			if e.Thread != threadID || !slices.Equal(e.Refs, []string{refs}) || refs != f.opener {
				t.Errorf("delivered thread %q refs %q, copied command names thread %q refs %q (review %s)", e.Thread, e.Refs, threadID, refs, f.opener)
			}
			if strings.TrimSuffix(e.Body, "\n") != tc.body {
				t.Errorf("delivered body %q, want %q", e.Body, tc.body)
			}
		})
	}
}

// A board an agent started refuses a review answer, as it refuses every
// owner answer, and nothing reaches the requester. The same answer from the
// owner's own board then goes through, so the refusal is the marker's.
func TestPageReviewAnswerRefusesAnAgentStartedBoard(t *testing.T) {
	t.Parallel()
	f := newReviewAnswerFixture(t)
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	owner := f.env.Run.(execRunner)
	for _, marker := range []string{sessionguard.ClaudeSessionEnv, sessionguard.CodexThreadEnv, sessionguard.ManagedSessionEnv} {
		runner := owner
		runner.amqEnv = append(slices.Clone(owner.amqEnv), marker+"=agent-session")
		f.env.Run = runner
		result := submitAnswer(t.Context(), f.store, f.env, state,
			board.AnswerRequest{Action: "answer", Item: f.key, Option: "Approve"}, func(context.Context) bool { return true })
		if result.Reason != boardOwnerIdentityRefusal || result.ID != "" || result.CheckThread != "" {
			t.Fatalf("%s review answer result = %+v", marker, result)
		}
	}
	if got := len(reviewReplies(t, f)); got != 0 {
		t.Fatalf("an agent-started board delivered %d review answers", got)
	}
	f.env.Run = owner
	result := submitAnswer(t.Context(), f.store, f.env, state,
		board.AnswerRequest{Action: "answer", Item: f.key, Option: "Approve"}, func(context.Context) bool { return true })
	if result.Reason != "" || result.ID == "" || len(reviewReplies(t, f)) != 1 {
		t.Fatalf("the owner's board review answer result = %+v", result)
	}
}

// The first answer closes the review. The same post again sends nothing and
// says the review was already answered; the mailbox holds one reply.
func TestPageReviewAnswerSentTwiceSendsOnce(t *testing.T) {
	t.Parallel()
	f := newReviewAnswerFixture(t)
	const approve = `{"action":"answer","item":"$ITEM","option":"Approve"}`
	if first := f.serve(f.request(approve)); first.Code != 200 {
		t.Fatalf("first answer status %d: %s", first.Code, first.Body.String())
	}
	second := f.serve(f.request(approve))
	var result board.AnswerResult
	if err := json.Unmarshal(second.Body.Bytes(), &result); err != nil || second.Code == 200 || result.Reason != "this review was already answered" {
		t.Fatalf("second answer status %d: %s", second.Code, second.Body.String())
	}
	if got := len(reviewReplies(t, f)); got != 1 {
		t.Fatalf("the mailbox holds %d review answers, want 1", got)
	}
}

// A review answer is confirmed only when the outbox record the send wrote
// refers to the opener. A record with no refs, or with other refs, did not
// carry the lineage.
func TestReviewAnswerRecordMustReferToTheOpener(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	write := func(t *testing.T, refs []string) string {
		t.Helper()
		id, err := format.NewMessageID(now)
		if err != nil {
			t.Fatal(err)
		}
		data, err := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle, To: []string{"asker"}, Thread: "p2p/asker__user", Created: now.Format(time.RFC3339Nano), Refs: refs, Kind: format.KindReviewResponse}, Body: "Go\nApproved."}.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		dir := fsq.AgentOutboxSent(root, thread.HumanHandle)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".md"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const opener = "opener-id"
	for _, tc := range []struct {
		name string
		refs []string
		want bool
	}{
		{"refers to the opener", []string{opener}, true},
		{"no refs", nil, false},
		{"other refs", []string{"another-id"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reviewRecordRefsOpener(root, write(t, tc.refs), opener); got != tc.want {
				t.Fatalf("confirmed = %v, want %v", got, tc.want)
			}
		})
	}
}
