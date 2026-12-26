package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	usagefacts "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// The plain check bounds old incidents. JSON keeps the complete drill-down.
func TestWriteCheckBoundsPlainTextAndKeepsJSONDrillDown(t *testing.T) {
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	messages := map[string]board.Message{}
	for _, id := range []string{"old", "older"} {
		messages["/base#"+id] = board.Message{
			Namespace: "/base", Key: "/base#" + id, Root: "/base/s1", Session: "s1",
			Copies: []board.MessageCopy{{Root: "/base/s1", Session: "s1", Agents: []string{"user", "builder"}}},
			ID:     id, Thread: "p2p/user__builder", From: "user", To: []string{"builder"}, Kind: "todo",
			Subject: "subject " + id, Created: old.Format(time.RFC3339Nano), EvidenceHash: id,
		}
	}
	snapshot.Generation = 1
	snapshot.PublishedAt = now
	snapshot.Input = board.Input{Now: now, Config: board.DefaultConfig(), Results: []board.NamedResult{{Name: "amq", Result: board.Result{
		Status: board.StatusOK, ObservedAt: now,
		AMQ:    &board.AMQContext{Project: "proj", Sessions: []board.SessionInfo{{Name: "s1", Path: "/base/s1"}}},
		Roster: []board.RosterEntry{{Session: "s1", Handle: "builder", Harness: usagefacts.Pi, ValidHandle: true, Counted: true, LastReadAt: old}},
	}}}}
	snapshot.Usage = &board.UsageView{Fleet: []board.Usage{{WindowTo: now}}, Accounts: []board.AccountUsage{{
		Harness: usagefacts.Pi, Listed: true,
		Workers: []board.WorkerUsage{{Session: "s1", Handle: "builder", Usage: []board.Usage{{Window: usagefacts.Window5h, AsOf: old}}}},
	}}}
	snapshot.Messages = messages
	snapshot.Tasks = map[string]board.Task{}
	snapshot.Facts = map[string]board.AliasFact{}
	model := snapshot.ProjectCheck(board.DefaultConfig(), now, board.Freshness{})
	problems, err := board.Check(model, board.DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	var plainCode int
	plain, stderr := captureTestOutput(t, func() { plainCode = writeCheck(false, now, model, problems, nil) })
	if plainCode != exitActionRequired || stderr != "" {
		t.Fatalf("plain code=%d stderr=%q", plainCode, stderr)
	}
	if strings.Contains(plain, "/base#old") || !strings.Contains(plain, "2 dormant silent-work alert") || !strings.Contains(plain, "amq-board check --json") {
		t.Fatalf("plain output = %q", plain)
	}
	var jsonCode int
	raw, stderr := captureTestOutput(t, func() { jsonCode = writeCheck(true, now, model, problems, nil) })
	if jsonCode != exitActionRequired || stderr != "" {
		t.Fatalf("JSON code=%d stderr=%q", jsonCode, stderr)
	}
	var document checkDocument
	if err := json.Unmarshal([]byte(raw), &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Problems) != 2 {
		t.Fatalf("JSON drill-down = %+v", document.Problems)
	}
	for i, problem := range document.Problems {
		if !strings.Contains(problem.Text, "amq thread settle --me user") {
			t.Fatalf("owner remedy missing from JSON: %+v", problem)
		}
		if problem.Request != model.PublicMessageKey(problems[i].Request) || problem.Request == problems[i].Request {
			t.Fatalf("JSON request did not use the public key: %+v", problem)
		}
		if problems[i].Request == "" || strings.Contains(problem.Request, "/base#") {
			t.Fatalf("private request was mutated or published: %+v", problems[i])
		}
	}
	if strings.Contains(raw, "/base#old") {
		t.Fatal("check JSON published a raw message key")
	}
}
