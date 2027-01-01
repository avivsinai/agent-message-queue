package board

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// Regression for agent-message-queue-mjjk: the published event below is a
// valid Beads child, but the retro reader rejected its dot and hid every valid
// delivery. A separately malformed task must be named without hiding it again.
func TestRetroDeliveryRetainsDottedBeadsChildAndOmitsMalformedEvent(t *testing.T) {
	const task = "agent-message-queue-9v4d.1"
	const deliveryID = "2026-12-17T16-15-41.364Z_pid84314_eb4320ef"
	since := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	until := since.Add(48 * time.Hour)
	state := Snapshot{
		BaseRoot: "/models", HistoryBaseline: since,
		Input:    Input{Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK}}}},
		Messages: map[string]Message{}, Facts: map[string]AliasFact{},
	}
	add := func(message Message) {
		message.Namespace = "models"
		message.Root = state.BaseRoot
		message.Key = message.Namespace + "#" + message.ID
		state.Messages[message.Key] = message
	}
	readyAt := time.Date(2026, 12, 17, 11, 28, 46, 217949000, time.UTC)
	startedAt := time.Date(2026, 12, 17, 11, 28, 47, 0, time.UTC)
	firstReviewAt := time.Date(2026, 12, 17, 13, 24, 8, 567447000, time.UTC)
	lastReviewAt := time.Date(2026, 12, 17, 15, 53, 43, 193479000, time.UTC)
	deliveredAt := time.Date(2026, 12, 17, 16, 15, 41, 364489000, time.UTC)
	add(Message{ID: "dispatch", Kind: format.KindTodo, Thread: format.DispatchThreadID(task), Session: "session1", From: "amit2", To: []string{"amit14"}, Created: readyAt.Format(time.RFC3339Nano), Context: map[string]any{"task_ref": task}})
	add(Message{ID: "move", Kind: format.KindTodo, Thread: format.DispatchThreadID(task), Session: "session1", From: "amit2", To: []string{"builder"}, Created: readyAt.Add(30 * time.Minute).Format(time.RFC3339Nano), Context: map[string]any{"task_ref": task, "predecessor": "dispatch"}})
	add(Message{ID: "move-after-delivery", Kind: format.KindTodo, Thread: format.DispatchThreadID(task), Session: "session1", From: "amit2", To: []string{"next-builder"}, Created: deliveredAt.Add(time.Hour).Format(time.RFC3339Nano), Context: map[string]any{"task_ref": task, "predecessor": "move"}})
	state.Facts["bead"] = AliasFact{Fact: Item{Namespace: "models", Ref: Ref{Kind: RefBead, ID: task}, Evidence: []Evidence{{Field: "started_at", Value: startedAt.Format(time.RFC3339Nano), At: startedAt}}}}
	for _, review := range []struct {
		request, response     string
		requestAt, responseAt time.Time
	}{
		{"request-1", "response-1", time.Date(2026, 12, 17, 13, 21, 15, 334599000, time.UTC), firstReviewAt},
		{"request-2", "response-2", time.Date(2026, 12, 17, 15, 51, 18, 388845000, time.UTC), lastReviewAt},
	} {
		add(Message{ID: review.request, Kind: format.KindReviewRequest, Thread: "p2p/agy__amit14", Session: "session1", From: "amit14", To: []string{"agy"}, Created: review.requestAt.Format(time.RFC3339Nano), Context: map[string]any{"task_ref": task}})
		add(Message{ID: review.response, Kind: format.KindReviewResponse, Thread: "p2p/agy__amit14", Session: "session1", From: "agy", To: []string{"amit14"}, Refs: []string{review.request}, Created: review.responseAt.Format(time.RFC3339Nano)})
	}
	add(Message{ID: deliveryID, Kind: "status", Thread: format.DispatchThreadID(task), Session: "session1", From: "merge-lead",
		Created: deliveredAt.Format(time.RFC3339Nano), Labels: []string{"done", "task:" + task},
		Context: map[string]any{"event": "delivered", "sha": "babc32e06f225579d3298c8c0298d9bec9821621", "size": "M", "task": task}})
	add(Message{ID: "malformed", Kind: "status", Session: "session1", From: "amit14", Created: deliveredAt.Add(time.Minute).Format(time.RFC3339Nano), Labels: []string{"task:bad task"},
		Context: map[string]any{"event": "delivered", "sha": strings.Repeat("a", 40), "size": "S", "task": "bad task"}})
	state.Input.Results[0].Result.AMQ = &AMQContext{Conversations: []Conversation{{Session: "session1", Handle: "builder", Provider: usage.Pi, ID: "native-builder", State: "ready"}}}
	// The seat changed its model before the dispatch, so only the later one did
	// the work.
	state.ModelUses = usage.ModelUses{"session1/builder": {
		{Harness: usage.Pi, ConversationID: "native-builder", From: readyAt.Add(-time.Hour), To: readyAt.Add(-time.Minute), Model: "earlier-model", Uses: 1},
		{Harness: usage.Pi, ConversationID: "native-builder", From: readyAt.Add(time.Minute), To: deliveredAt, Model: "kimi-k3.1-pro", Uses: 1},
	}}

	report := state.deliveryHistory(since, until, until)
	if !report.HistoryCovered || report.OmittedTasks != 1 || report.OmittedReasons["invalid_task_id"] != 1 || len(report.Rows) != 1 {
		t.Fatalf("delivery coverage = %+v", report)
	}
	row := report.Rows[0]
	if row.Task != task || row.DeliveryEventID != deliveryID || row.Seat != "builder" || row.Size == nil || *row.Size != "M" {
		t.Fatalf("delivery identity = %+v", row)
	}
	assertRetroDeliveryTime(t, "ready", row.ReadyAt, readyAt)
	assertRetroDeliveryTime(t, "started", row.StartedAt, startedAt)
	if row.StartSource != "recorded" {
		t.Fatalf("recorded start source = %q", row.StartSource)
	}
	assertRetroDeliveryTime(t, "first review", row.FirstReviewAt, firstReviewAt)
	assertRetroDeliveryTime(t, "last review", row.LastReviewAt, lastReviewAt)
	if row.ReviewRounds == nil || *row.ReviewRounds != 2 || row.Model != "kimi-k3.1-pro" || row.ModelStatus != "observed" {
		t.Fatalf("review/model = %+v", row)
	}
	if row.MergedAt != nil {
		t.Fatalf("old event gained an unrecorded merge time: %+v", row)
	}
	history, err := state.ModelHistory(since, until)
	if err != nil || history.Report.Window.Covered || history.Report.Window.UnknownCode != "invalid_event" || history.InvalidEvents != 1 {
		t.Fatalf("strict model history changed: history=%+v err=%v", history.Report, err)
	}
	var text bytes.Buffer
	if err := state.WriteRetroText(&text, RetroView{Since: since, Delivery: &report}, "48h"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{task, "review_rounds=2", "ready=" + readyAt.Format(time.RFC3339Nano), "first_review=" + firstReviewAt.Format(time.RFC3339Nano), "Omitted task events: 1 (invalid_task_id=1)"} {
		if !strings.Contains(text.String(), want) {
			t.Fatalf("text does not contain %q:\n%s", want, text.String())
		}
	}
}

// PR #3191 review: a builder's legacy done reply has no dispatch assignment
// or typed seat. Only a recorder's self-addressed event stays unknown.
func TestRetroDeliveryLegacyAttributionWithoutTypedSeat(t *testing.T) {
	const task = "agent-message-queue-legacy"
	since := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	assignedAt := since.Add(30 * time.Minute).Format(time.RFC3339Nano)
	tests := []struct {
		name        string
		assignments []Message
		to          []string
		seat        string
		reason      string
	}{
		{name: "builder reply", to: []string{"lead"}, seat: "merge-lead", reason: "team_record_unavailable"},
		{name: "self recorder event", to: []string{"merge-lead"}, reason: "seat_assignment_missing"},
		{name: "ambiguous", to: []string{"lead"}, reason: "seat_assignment_ambiguous", assignments: []Message{
			{ID: "assignment-a", Kind: format.KindTodo, Thread: format.DispatchThreadID(task), Session: "session1", From: "lead", To: []string{"builder-a"}, Created: assignedAt, Context: map[string]any{"task_ref": task}},
			{ID: "assignment-b", Kind: format.KindTodo, Thread: format.DispatchThreadID(task), Session: "session1", From: "lead", To: []string{"builder-b"}, Created: assignedAt, Context: map[string]any{"task_ref": task, "predecessor": "assignment-a"}},
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			message := Message{ID: "delivery", Key: "models#delivery", Namespace: "models", Root: "/models",
				Kind: "status", Thread: format.DispatchThreadID(task), Session: "session1", From: "merge-lead", To: test.to,
				Created: since.Add(time.Hour).Format(time.RFC3339Nano), Labels: []string{"done", "task:" + task},
				Context: map[string]any{"event": "delivered", "sha": strings.Repeat("a", 40), "task": task}}
			state := Snapshot{BaseRoot: "/models", HistoryBaseline: since,
				Input:    Input{Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK}}}},
				Messages: map[string]Message{message.Key: message}, Facts: map[string]AliasFact{}}
			for _, assignment := range test.assignments {
				assignment.Namespace, assignment.Root = "models", "/models"
				assignment.Key = "models#" + assignment.ID
				state.Messages[assignment.Key] = assignment
			}
			report := state.deliveryHistory(since, since.Add(24*time.Hour), since.Add(24*time.Hour))
			if len(report.Rows) != 1 {
				t.Fatalf("legacy delivery rows = %+v", report.Rows)
			}
			row := report.Rows[0]
			if row.Seat != test.seat || row.ModelReason != test.reason ||
				(test.reason != "" && !strings.Contains(strings.Join(row.Reasons, ","), test.reason)) {
				t.Fatalf("legacy delivery attribution = %+v", row)
			}
			history, err := state.ModelHistory(since, since.Add(24*time.Hour))
			if err != nil || len(history.Tasks) != 1 || history.Tasks[0].Seat != test.seat || history.Tasks[0].ModelReason != test.reason {
				t.Fatalf("model history attribution = %+v, %v", history.Tasks, err)
			}
		})
	}
}

func retroDeliveryReleaseState(since, mergedAt time.Time, releasedAt time.Time) Snapshot {
	deliveredAt := mergedAt.Add(time.Minute)
	latestReleaseAt := mergedAt.Add(3 * 7 * 24 * time.Hour)
	sha := strings.Repeat("c", 40)
	evidence := []Evidence{{Field: "merge_sha", Value: sha}, {Field: "default_base_merge", Value: "true"}, {Field: "latest_release", Value: "v1.2.3@" + latestReleaseAt.Format(time.RFC3339Nano)}}
	if !releasedAt.IsZero() {
		evidence = append(evidence, Evidence{Field: "released_at", Value: releasedAt.Format(time.RFC3339Nano)})
	}
	state := Snapshot{
		HistoryBaseline: since, Messages: map[string]Message{},
		Input: Input{Results: []NamedResult{
			{Name: "amq-history", Result: Result{Status: StatusOK}},
			{Name: "github", Result: Result{Items: []Item{{
				Ref: Ref{Kind: RefForge, ID: "github.com/octo-org/demo#7"}, Reason: Reason{Field: "mergedAt", Since: mergedAt.Add(-time.Second)}, Evidence: evidence,
			}}}},
		}},
	}
	state.Messages["delivery"] = Message{Namespace: "models", Root: "/models", Key: "delivery", ID: "delivery", Kind: "status", Session: "session1", From: "merge-lead", Created: deliveredAt.Format(time.RFC3339Nano), Labels: []string{"task:task-1"},
		Context: map[string]any{"event": "delivered", "task": "task-1", "seat": "worker", "sha": sha, "size": "S", "pr": 7, "repository": "octo-org/demo", "merged_at": mergedAt.Format(time.RFC3339Nano)}}
	return state
}

// Regression from the PR #3171 review: latest_release is the repository's
// newest release, not evidence that it contains this delivery's change.
func TestRetroDeliveryUsesRecordedMergeTimeAndIgnoresLatestRelease(t *testing.T) {
	since := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	mergedAt := since.Add(2 * time.Hour)
	state := retroDeliveryReleaseState(since, mergedAt, time.Time{})
	through := mergedAt.Add(3 * 7 * 24 * time.Hour)
	until := mergedAt.Add(time.Minute)
	report := state.deliveryHistory(since, through, through)
	if len(report.Rows) != 1 {
		t.Fatalf("rows = %+v", report.Rows)
	}
	assertRetroDeliveryTime(t, "merged", report.Rows[0].MergedAt, mergedAt)
	assertRetroDeliveryTime(t, "delivered", &report.Rows[0].DeliveredAt, mergedAt)
	if report.Rows[0].Seat != "worker" {
		t.Fatalf("delivery credited to %q, want assignee worker", report.Rows[0].Seat)
	}
	history, err := state.ModelHistory(since, until)
	if err != nil || len(history.Tasks) != 1 || history.Tasks[0].Seat != "worker" || history.Tasks[0].DeliveredAt == nil || !history.Tasks[0].DeliveredAt.Equal(mergedAt) {
		t.Fatalf("model history did not use assignee and merge time: tasks=%+v err=%v", history.Tasks, err)
	}
	encoded, err := json.Marshal(report.Rows[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if raw, ok := fields["released_at"]; !ok || string(raw) != "null" {
		t.Fatalf("latest repository release leaked into delivery %s", encoded)
	}
	if raw, ok := fields["release_reason"]; !ok || string(raw) != `"release_unavailable"` {
		t.Fatalf("null release has no explicit reason: %s", encoded)
	}
}

func TestRetroDeliveryReleasedAtAndComparisonCutoff(t *testing.T) {
	since := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	mergedAt := since.Add(2 * time.Hour)
	releasedAt := mergedAt.Add(2 * time.Hour)
	for _, test := range []struct {
		name         string
		through      time.Time
		wantReleased *time.Time
		wantReason   string
	}{
		{name: "first containing release", through: releasedAt.Add(time.Hour), wantReleased: &releasedAt},
		{name: "release after comparison window", through: releasedAt.Add(-time.Hour), wantReason: "released_after_window"},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := retroDeliveryReleaseState(since, mergedAt, releasedAt)
			report := state.deliveryHistory(since, test.through, test.through)
			if len(report.Rows) != 1 {
				t.Fatalf("rows = %+v", report.Rows)
			}
			row := report.Rows[0]
			if test.wantReleased == nil {
				if row.ReleasedAt != nil {
					t.Fatalf("released_at = %v, want null", row.ReleasedAt)
				}
			} else {
				assertRetroDeliveryTime(t, "released", row.ReleasedAt, *test.wantReleased)
			}
			if row.ReleaseReason != test.wantReason {
				t.Errorf("release_reason = %q, want %q", row.ReleaseReason, test.wantReason)
			}
			var text strings.Builder
			if err := writeRetroDeliveryCohort(&text, report); err != nil {
				t.Fatal(err)
			}
			want := "released=" + retroDeliveryTime(test.wantReleased)
			if test.wantReason != "" {
				want += " (" + test.wantReason + ")"
			}
			if !strings.Contains(text.String(), want) {
				t.Errorf("text does not contain %q:\n%s", want, text.String())
			}
		})
	}
}

func assertRetroDeliveryTime(t *testing.T, field string, got *time.Time, want time.Time) {
	t.Helper()
	if got == nil || !got.Equal(want) {
		t.Fatalf("%s = %v, want %s", field, got, want.Format(time.RFC3339Nano))
	}
}
