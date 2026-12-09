package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func retroCommandMessage(id, kind, thread, from string, to []string, session string, at time.Time, refs ...string) board.Message {
	root := "/base/" + session
	return board.Message{
		Namespace: "/base", Key: "/base#" + id, Root: root, Session: session,
		ID: id, Thread: thread, From: from, To: to, Subject: "demo " + id, Kind: kind,
		Created: at.UTC().Format(time.RFC3339Nano), Refs: refs,
		Copies: []board.MessageCopy{{Root: root, Session: session, Agents: append([]string{from}, to...)}},
	}
}

// retroCommandFixture is sealed request history with fixed clock boundaries.
func retroCommandFixture() board.Snapshot {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	window := 14 * 24 * time.Hour
	since, previousStart := now.Add(-window), now.Add(-2*window)
	messages := []board.Message{
		retroCommandMessage("old-todo", "todo", "old-todo", "alice", []string{"bob"}, "s1", previousStart),
		retroCommandMessage("old-reply", "status", "old-todo", "bob", []string{"alice"}, "s1", previousStart.Add(10*time.Minute), "old-todo"),
		retroCommandMessage("old-correction", "status", "old-todo", "alice", []string{"bob"}, "s1", previousStart.Add(12*time.Minute), "old-todo", "old-reply"),
		retroCommandMessage("old-done", "status", "old-todo", "bob", []string{"alice"}, "s1", previousStart.Add(15*time.Minute), "old-todo", "old-reply", "old-correction"),
		retroCommandMessage("old-open", "todo", "old-open", "alice", []string{"bob"}, "s1", previousStart.Add(time.Hour)),
		retroCommandMessage("new-todo", "todo", "new-todo", "alice", []string{"bob"}, "s1", since),
		retroCommandMessage("new-reply", "status", "new-todo", "bob", []string{"alice"}, "s1", since.Add(5*time.Minute), "new-todo"),
		retroCommandMessage("new-correction", "status", "new-todo", "alice", []string{"bob"}, "s1", since.Add(10*time.Minute), "new-todo", "new-reply"),
		retroCommandMessage("new-followup", "status", "new-todo", "alice", []string{"alice"}, "s1", since.Add(20*time.Minute), "new-todo"),
		retroCommandMessage("new-done", "status", "new-todo", "bob", []string{"alice"}, "s1", since.Add(30*time.Minute), "new-todo", "new-reply", "new-correction"),
		retroCommandMessage("carol-open", "todo", "carol-open", "alice", []string{"carol"}, "s1", since.Add(time.Minute)),
		retroCommandMessage("future", "todo", "future", "alice", []string{"bob"}, "s1", now),
	}
	messages[3].Labels = []string{"done"}
	messages[8].Labels = []string{"follow-up"}
	messages[9].Labels = []string{"done"}
	byKey := make(map[string]board.Message, len(messages))
	for _, message := range messages {
		byKey[message.Key] = message
	}
	return board.Snapshot{
		Generation: 1, ProjectID: "demo", PublishedAt: now, HistoryBaseline: previousStart,
		Input: board.Input{
			Config: board.DefaultConfig(),
			Results: []board.NamedResult{
				{Name: "amq", Result: board.Result{Status: board.StatusOK, AMQ: &board.AMQContext{Project: "demo"}}},
				{Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: now}},
			},
		},
		Messages: byKey,
	}
}

func retroCommandDelta(t *testing.T, comparison board.RetroComparison, handle string) board.RetroSeatDelta {
	t.Helper()
	for _, seat := range comparison.Seats {
		if seat.Handle == handle {
			return seat
		}
	}
	t.Fatalf("no delta for seat %s: %+v", handle, comparison.Seats)
	return board.RetroSeatDelta{}
}

func TestRetroComparisonPublishedTextAndJSON(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fixture := retroCommandFixture()
	cfg := board.FileConfig{Board: fixture.Input.Config}
	code := 0
	output := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, cfg, "14d", true, true, board.Freshness{}, now)
	})
	if code != 0 {
		t.Fatalf("comparison JSON exit = %d", code)
	}
	var payload struct {
		Schema string `json:"schema"`
		board.RetroComparison
	}
	if err := json.Unmarshal([]byte(output), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Schema != board.RetroComparisonSchema {
		t.Fatalf("schema = %q", payload.Schema)
	}
	comparison := payload.RetroComparison
	if !comparison.Current.Covered || !comparison.Previous.Covered || !comparison.Current.Since.Equal(now.Add(-14*24*time.Hour)) || !comparison.Previous.Since.Equal(now.Add(-28*24*time.Hour)) || !comparison.Previous.Until.Equal(comparison.Current.Since) || !comparison.Current.Until.Equal(now) {
		t.Fatalf("exact adjacent bounds = %+v", comparison)
	}
	if comparison.Current.Retro == nil || comparison.Current.Retro.Requests != 2 || comparison.Previous.Retro == nil || comparison.Previous.Retro.Requests != 2 {
		t.Fatalf("current/future boundary mishandled: %+v", comparison)
	}
	bob := retroCommandDelta(t, comparison, "bob")
	if bob.Presence != "both" || bob.Deltas["requests"] == nil || *bob.Deltas["requests"] != -1 || bob.Deltas["first_reply_median_seconds"] == nil || *bob.Deltas["first_reply_median_seconds"] != -300 || bob.Deltas["done_median_seconds"] == nil || *bob.Deltas["done_median_seconds"] != 900 || bob.Deltas["rework_rounds"] == nil || *bob.Deltas["rework_rounds"] != 0 {
		t.Fatalf("known count/sample deltas = %+v", bob)
	}
	carol := retroCommandDelta(t, comparison, "carol")
	if carol.Presence != "new" || carol.Deltas["requests"] != nil || carol.Deltas["first_reply_median_seconds"] != nil {
		t.Fatalf("one-window seat borrowed zero values: %+v", carol)
	}
	text := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, cfg, "14d", false, true, board.Freshness{}, now)
	})
	if code != 0 {
		t.Fatalf("comparison text exit = %d", code)
	}
	for _, want := range []string{
		"Current window [2026-11-26T12:00:00Z, 2026-12-10T12:00:00Z) (14d)",
		"Previous window [2026-11-12T12:00:00Z, 2026-11-26T12:00:00Z) (14d)",
		"first reply delta", "-5 min", "+15 min", "both", "new",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text output lacks %q:\n%s", want, text)
		}
	}
	fmt.Print("RETRO_TEXT_START\n" + text + "RETRO_TEXT_END\n")
}

func TestRetroComparisonWithholdsPartialHistory(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fixture := retroCommandFixture()
	for i := range fixture.Input.Results {
		if fixture.Input.Results[i].Name == "amq-history" {
			fixture.Input.Results[i].Result.Coverage.Truncated = 1
		}
	}
	var output string
	code := 0
	output = captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, board.FileConfig{Board: fixture.Input.Config}, "14d", true, true, board.Freshness{}, now)
	})
	if code != 0 {
		t.Fatalf("partial-history JSON exit = %d", code)
	}
	var comparison board.RetroComparison
	if err := json.Unmarshal([]byte(output), &comparison); err != nil {
		t.Fatal(err)
	}
	if comparison.Current.UnknownCode != "history_incomplete" || comparison.Previous.UnknownCode != "history_incomplete" || comparison.Seats != nil {
		t.Fatalf("partial history produced comparison values: %+v", comparison)
	}
	text := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, board.FileConfig{Board: fixture.Input.Config}, "14d", false, true, board.Freshness{}, now)
	})
	if !strings.Contains(text, "Changes: unknown") {
		t.Fatalf("partial history did not stay unknown in text: %s", text)
	}
}

func TestRetroDefaultStaysUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fixture := retroCommandFixture()
	code := 0
	text := captureTestStdout(t, func() {
		code = retroPublished(fixture, board.FileConfig{Board: fixture.Input.Config}, "14d", false, now)
	})
	if code != 0 || !strings.HasPrefix(text, "Retro since ") || !strings.Contains(text, "· 3 requests") || strings.Contains(text, "Deltas (current - previous)") {
		t.Fatalf("default text changed: exit=%d output=%s", code, text)
	}
	output := captureTestStdout(t, func() {
		code = retroPublished(fixture, board.FileConfig{Board: fixture.Input.Config}, "14d", true, now)
	})
	var head struct {
		Schema   string          `json:"schema"`
		Requests int             `json:"requests"`
		Current  json.RawMessage `json:"current"`
	}
	if err := json.Unmarshal([]byte(output), &head); err != nil {
		t.Fatal(err)
	}
	if code != 0 || head.Schema != board.RetroSchema || head.Requests != 3 || head.Current != nil {
		t.Fatalf("default JSON changed: exit=%d head=%+v", code, head)
	}
}

func TestRetroCompareRefusesOverlargeDuration(t *testing.T) {
	if period, err := board.ParseDuration("60000d"); err != nil || period <= board.RetroComparisonMaxPeriod {
		t.Fatalf("test duration does not exercise doubled-window overflow: %v, %v", period, err)
	}
	code := 0
	stderr := captureTestStderr(t, func() {
		code = runRetro([]string{"--compare", "--since", "60000d", "--json"})
	})
	if code != exitUsage || !strings.Contains(stderr, "cannot form two adjacent windows") {
		t.Fatalf("overlarge duration exit=%d stderr=%q", code, stderr)
	}
}
