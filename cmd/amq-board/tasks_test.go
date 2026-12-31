package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func TestParseTasksOptions(t *testing.T) {
	if opts, code := parseTasksOptions([]string{"--since", "7d", "--limit", "25", "--json"}); code != 0 || opts.since != "7d" || opts.limit != 25 || !opts.json {
		t.Fatalf("valid parse = %+v code=%d", opts, code)
	}
	for _, bad := range [][]string{
		{"--since", "0s"},
		{"--since", "bad"},
		{"--request-refresh-after", "-1m"},
		{"--limit", "0"},
		{"--limit", "501"},
		{"extra-arg"},
	} {
		if _, code := parseTasksOptions(bad); code != exitUsage {
			t.Fatalf("parseTasksOptions(%v) exit = %d, want %d", bad, code, exitUsage)
		}
	}
}

func TestExportTasksAtomicOutAndPrivacy(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	baseRoot := t.TempDir()
	start := now.Add(-15 * time.Minute)
	p := 0.25
	identity, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(baseRoot, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.CommitState(t.Context(), board.Acquisition{
		ProjectID: initial.ProjectID,
		ModelUses: boardusage.ModelUses{
			"s1/worker": {{Harness: boardusage.Claude, ConversationID: "41111111-2222-4333-8444-555555555555", Model: "claude-opus-4-6", From: now.Add(-time.Minute), To: now.Add(-time.Minute), Uses: 1}},
		},
		Input: board.Input{
			Now: now,
			Results: []board.NamedResult{
				{
					Name: "amq",
					Result: board.Result{
						Status:     board.StatusOK,
						ObservedAt: now,
						AMQ: &board.AMQContext{
							BaseRoot: baseRoot,
							Conversations: []board.Conversation{
								{Session: "s1", Handle: "worker", Provider: boardusage.Claude, ID: "41111111-2222-4333-8444-555555555555", State: "ready"},
							},
						},
						Roster: []board.RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, StartedAt: now.Add(-time.Hour)}},
					},
				},
				{Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: now}},
				{
					Name: "beads",
					Result: board.Result{
						Status:     board.StatusOK,
						ObservedAt: now,
						Namespace:  filepath.Join(baseRoot, ".beads"),
						Items: []board.Item{{
							Source: "beads", Namespace: filepath.Join(baseRoot, ".beads"), Ref: board.Ref{Kind: board.RefBead, ID: "demo-1"},
							Title: "Ship tasks export", State: board.StateActive, Structural: true,
							Owner:     board.Owner{Kind: board.OwnerAgent, Handle: "worker"},
							Reason:    board.Reason{Field: "status", Text: "bead in progress", Since: start},
							UpdatedAt: start,
							Evidence:  []board.Evidence{{Field: "started_at", At: start}},
						}},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.PublishedAt = now.Add(-2 * time.Second)
	historyRows := map[boardusage.SessionRef][]edge.HistoryLine{
		{Harness: boardusage.Claude, ID: "41111111-2222-4333-8444-555555555555"}: {
			{Session: "41111111-2222-4333-8444-555555555555", At: start.Add(5 * time.Minute), Counts: edge.HistoryCounts{In: 1000, Out: 200, Cost: &p}},
		},
	}

	outPath := filepath.Join(t.TempDir(), "tasks.json")
	opts := tasksOptions{since: "14d", limit: 50, out: outPath, json: true}
	period, err := board.ParseDuration(opts.since)
	if err != nil {
		t.Fatal(err)
	}
	projection, err := board.PrepareTaskActivity(s, board.DefaultConfig(), board.Freshness{Generation: s.Generation, At: now}, now, board.TaskActivityOptions{Since: period, Limit: opts.limit})
	if err != nil {
		t.Fatal(err)
	}
	report, err := projection.Project(historyRows, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeTasksReport(report, opts); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{"41111111-2222", baseRoot} {
		if strings.Contains(text, secret) {
			t.Fatalf("tasks export leaked %q: %s", secret, text)
		}
	}
	var doc board.TaskActivityReport
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode tasks.json: %v", err)
	}
	if doc.Schema != board.TasksSchema || len(doc.Active) != 1 || doc.Active[0].BeadID != "demo-1" ||
		doc.Active[0].Tokens == nil || doc.Active[0].Tokens.Total != 1200 {
		t.Fatalf("decoded report = %+v", doc)
	}
}
