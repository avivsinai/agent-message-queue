package board

import (
	"strings"
	"testing"
	"time"
)

func TestRetroEscapesUniqueLeadsAndDuplicateFixMessages(t *testing.T) {
	aliceReview := escapeReview("review-a", "/work", "alice", "s1", "task-a", "pass", requestNow)
	bobReview := escapeReview("review-b", "/work", "bob", "s1", "task-b", "pass", requestNow.Add(time.Hour))
	messages := []Message{
		aliceReview, bobReview,
		escapeFix("fix-a1", "/work", "fix-a", "task-a", requestNow.Add(48*time.Hour)),
		escapeFix("fix-a2", "/work", "fix-a", "task-a", requestNow.Add(49*time.Hour)),
		escapeFix("fix-b", "/work", "fix-b", "task-b", requestNow.Add(50*time.Hour)),
	}
	snapshot := requestSnapshot(messages...)
	duplicateReview := aliceReview
	snapshot.Messages["/work#copy-review-a"] = duplicateReview
	since, until := requestNow.Add(-time.Hour), requestNow.Add(24*time.Hour)
	got := snapshot.RetroEscapes(since, until)
	if got.Matched != 2 || got.Total != 2 || got.Unknown != 0 || len(got.Leads) != 2 || len(got.Unresolved) != 0 {
		t.Fatalf("escape summary = %+v", got)
	}
	for i, lead := range []string{"alice", "bob"} {
		row := got.Leads[i]
		if row.Handle != lead || row.Session != "s1" || row.Escapes != 1 || row.Matched != 1 || row.Total != 1 || row.Unknown != 0 || len(row.Events) != 1 {
			t.Errorf("lead %d = %+v", i, row)
		}
	}
	if got.Leads[0].Events[0].ReviewEventIDs[0] != "review-a" || strings.Join(got.Leads[0].Events[0].FixEventIDs, ",") != "fix-a1,fix-a2" {
		t.Errorf("event lineage = %+v", got.Leads[0].Events[0])
	}

	view := snapshot.Retro(since, until, DefaultConfig())
	var text strings.Builder
	if err := snapshot.WriteRetroText(&text, view, "25h"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"s1/alice: 1 escape (1 of 1 fix-of task matched)", "s1/bob: 1 escape (1 of 1 fix-of task matched)"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("retro text lacks %q:\n%s", want, text.String())
		}
	}
}

func TestRetroEscapeUnknownOrigins(t *testing.T) {
	conflictingReview := escapeReview("review", "/work", "alice", "s1", "task-1", "pass", requestNow)
	conflictingCopy := escapeReview("review", "/work", "alice", "s1", "task-1", "fix", requestNow)
	conflictingCopy.Key += "-copy"
	tests := []struct {
		name, reason string
		messages     []Message
	}{
		{name: "missing", reason: "review_missing", messages: []Message{escapeFix("fix", "/work", "fix-1", "task-1", requestNow)}},
		{name: "non pass", reason: "non_pass", messages: []Message{
			escapeReview("review", "/work", "alice", "s1", "task-1", "fix", requestNow),
			escapeFix("fix", "/work", "fix-1", "task-1", requestNow),
		}},
		{name: "ambiguous", reason: "ambiguous_origin", messages: []Message{
			escapeReview("review-1", "/work", "alice", "s1", "task-1", "pass", requestNow),
			escapeReview("review-2", "/work", "bob", "s1", "task-1", "pass", requestNow),
			escapeFix("fix", "/work", "fix-1", "task-1", requestNow),
		}},
		{name: "conflicting review", reason: "conflicting_origin", messages: []Message{
			conflictingReview, conflictingCopy,
			escapeFix("fix", "/work", "fix-1", "task-1", requestNow),
		}},
		{name: "other namespace", reason: "review_missing", messages: []Message{
			escapeReview("review", "/one", "alice", "s1", "task-1", "pass", requestNow),
			escapeFix("fix", "/two", "fix-1", "task-1", requestNow),
		}},
		{name: "unknown lead", reason: "lead_unknown", messages: []Message{
			escapeReview("review", "/work", "", "s1", "task-1", "pass", requestNow),
			escapeFix("fix", "/work", "fix-1", "task-1", requestNow),
		}},
		{name: "conflicting fix lineage", reason: "conflicting_fix_of", messages: []Message{
			escapeReview("review-a", "/work", "alice", "s1", "task-a", "pass", requestNow),
			escapeReview("review-b", "/work", "bob", "s1", "task-b", "pass", requestNow),
			escapeFix("fix-1", "/work", "fix-shared", "task-a", requestNow),
			escapeFix("fix-2", "/work", "fix-shared", "task-b", requestNow),
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := requestSnapshot(test.messages...).RetroEscapes(requestNow.Add(-time.Hour), requestNow.Add(time.Hour))
			if got.Matched != 0 || got.Total != 1 || got.Unknown != 1 || len(got.Leads) != 0 || len(got.Unresolved) != 1 {
				t.Fatalf("escape summary = %+v", got)
			}
			if got.Unresolved[0].Reason != test.reason {
				t.Fatalf("reason = %q, want %q", got.Unresolved[0].Reason, test.reason)
			}
		})
	}
}

func TestRetroEscapeCohortAndTextUnknown(t *testing.T) {
	messages := []Message{
		escapeReview("review-old", "/work", "alice", "s1", "task-old", "pass", requestNow.Add(-48*time.Hour)),
		escapeFix("fix-old", "/work", "fix-old", "task-old", requestNow),
		escapeReview("review-new", "/work", "alice", "s1", "task-new", "pass", requestNow),
		escapeFix("fix-new", "/work", "fix-new", "task-new", requestNow.Add(72*time.Hour)),
		escapeFix("fix-missing-old", "/work", "fix-missing-old", "task-missing-old", requestNow.Add(-48*time.Hour)),
	}
	snapshot := requestSnapshot(messages...)
	got := snapshot.RetroEscapes(requestNow.Add(-time.Hour), requestNow.Add(time.Hour))
	if got.Matched != 1 || got.Total != 1 || got.Unknown != 0 || len(got.Unresolved) != 0 || got.Leads[0].Events[0].Task != "fix-new" {
		t.Fatalf("cohort = %+v", got)
	}
	var text strings.Builder
	view := snapshot.Retro(requestNow.Add(-time.Hour), requestNow.Add(time.Hour), DefaultConfig())
	if err := snapshot.WriteRetroText(&text, view, "25h"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "s1/alice: 1 escape") {
		t.Fatalf("matched lead missing from text:\n%s", text.String())
	}

	timeless := escapeFix("fix-timeless", "/work", "fix-timeless", "task-missing", time.Time{})
	timeless.Created = ""
	got = requestSnapshot(timeless).RetroEscapes(requestNow.Add(-time.Hour), requestNow.Add(time.Hour))
	if got.Unknown != 1 || got.Unresolved[0].Reason != "fix_time_unknown" {
		t.Fatalf("timeless fix = %+v", got)
	}
	view = requestSnapshot(timeless).Retro(requestNow.Add(-time.Hour), requestNow.Add(time.Hour), DefaultConfig())
	text.Reset()
	if err := requestSnapshot(timeless).WriteRetroText(&text, view, "25h"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "unknown origins: 1 fix-of task · fix_time_unknown") {
		t.Fatalf("unknown-origin text missing:\n%s", text.String())
	}
}

func TestRetroEscapeMalformedFixKeepsDisplayTask(t *testing.T) {
	fix := escapeFix("fix", "/work", "fix-1", "task-1", requestNow)
	fix.Context = nil
	got := requestSnapshot(fix).RetroEscapes(requestNow.Add(-time.Hour), requestNow.Add(time.Hour))
	if got.Total != 1 || got.Unknown != 1 || got.Unresolved[0].Task != "fix-1" {
		t.Fatalf("malformed fix = %+v", got)
	}
}

func escapeReview(id, namespace, lead, session, task, verdict string, at time.Time) Message {
	message := requestMessage(id, "status", "quality", lead, []string{"worker"}, session, at)
	message.Namespace, message.Key = namespace, namespace+"#"+id
	message.Labels = []string{"task:" + task}
	message.Context = map[string]any{"event": "reviewed", "task": task, "verdict": verdict, "round": float64(1), "findings": []any{}, "false_done": false}
	return message
}

func escapeFix(id, namespace, task, origin string, at time.Time) Message {
	message := requestMessage(id, "status", "quality", "worker", []string{"alice"}, "s1", at)
	message.Namespace, message.Key = namespace, namespace+"#"+id
	message.Labels = []string{"task:" + task, "fix-of:" + origin}
	message.Context = map[string]any{"event": "delivered", "task": task, "sha": "0123456789abcdef0123456789abcdef01234567", "size": "M"}
	return message
}
