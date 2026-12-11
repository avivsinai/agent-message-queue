package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

var ownerAuditCommandNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func ownerAuditCommandState() board.Snapshot {
	return board.Snapshot{Generation: 1, PublishedAt: ownerAuditCommandNow, Messages: map[string]board.Message{},
		Input: board.Input{Results: []board.NamedResult{{Name: "amq-history", Result: board.Result{Status: board.StatusOK, Coverage: board.Coverage{}, Roster: []board.RosterEntry{{Session: "", Handle: "lead", Role: "lead"}}}}}},
	}
}

func ownerAuditCommandReview(state *board.Snapshot, id string, findings int) {
	state.Messages["fleet#"+id] = board.Message{Namespace: "fleet", Root: "fleet", Key: "fleet#" + id, ID: id,
		Kind: format.KindReviewResponse, Created: "2026-01-01T00:00:00Z",
		Context: map[string]any{"event": "reviewed", "task": "demo-1", "verdict": "pass", "findings": []any{
			map[string]any{"sev": "high", "miss": "X1", "in_brief": true},
			map[string]any{"sev": "med", "miss": "X2", "in_brief": false},
			map[string]any{"sev": "low", "miss": "X3", "in_brief": false},
		}}}
}

func ownerAuditCommandMessage(state *board.Snapshot, id, thread, kind string, at time.Time, labels []string, refs ...string) {
	from, to := "lead", "user"
	if kind != format.KindQuestion {
		from, to = to, from
	}
	message := board.Message{Namespace: "fleet", Root: "fleet", Key: "fleet#" + id, ID: id, Thread: thread,
		Kind: kind, From: from, To: []string{to}, Created: at.Format(time.RFC3339), Labels: labels, Refs: refs}
	if slices.Contains(labels, board.OwnerAuditLabel) {
		if batch, ok := state.SelectOwnerAuditBatch(1); ok {
			message.Context = batch.Context()
		}
	}
	state.Messages["fleet#"+id] = message
}

func runOwnerAuditCommand(t *testing.T, state board.Snapshot, cfg board.FileConfig, batch bool) (int, string) {
	t.Helper()
	code := 0
	output := captureTestStdout(t, func() {
		code = retroOwnerAuditAt(state, cfg, board.Freshness{}, ownerAuditCommandNow, true, batch)
	})
	if code == 0 {
		if !json.Valid([]byte(output)) {
			t.Fatalf("output is not JSON: %s", output)
		}
		return code, output
	}
	var envelope struct {
		Schema string `json:"schema"`
		Due    bool   `json:"due"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("not-due output = %s: %v", output, err)
	}
	if envelope.Schema != board.OwnerAuditGateSchema || envelope.Due {
		t.Fatalf("not-due envelope = %#v", envelope)
	}
	return code, envelope.Reason
}

func TestRetroOwnerAuditGateAndBatchCLI(t *testing.T) {
	cfg := board.DefaultFileConfig()
	state := ownerAuditCommandState()
	ownerAuditCommandReview(&state, "2026-01-02T03-04-05.006Z_pid123_abcd1234", 3)
	if code, reason := runOwnerAuditCommand(t, state, cfg, false); code != 3 || reason != "disabled" {
		t.Fatalf("default gate = %d, %q", code, reason)
	}

	cfg.Board.OwnerAudit.Enabled = true
	cfg.Board.OwnerAudit.MaxFindings = 2
	code, text := runOwnerAuditCommand(t, state, cfg, true)
	if code != 0 {
		t.Fatalf("batch exit = %d, text = %s", code, text)
	}
	var document board.OwnerAuditQuestion
	if err := json.Unmarshal([]byte(text), &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Batch.Findings) != 2 || document.Batch.Findings[1].Index != 1 || document.QuestionText == "" {
		t.Fatalf("batch = %#v", document)
	}
}

func TestOwnerAuditGateRejectsRetroReviewsFlag(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_BASE_ROOT", root)
	t.Setenv("AM_SESSION", "")
	code := 0
	stderr := captureTestStderr(t, func() { code = runRetro([]string{"--gate", "owner-audit", "--reviews", "--json"}) })
	if code != exitUsage || !strings.Contains(stderr, "owner-audit gates accept only") {
		t.Fatalf("owner-audit reviews flag exit=%d stderr=%q", code, stderr)
	}
}

func TestOwnerAuditAnsweredQualityQuestionDoesNotSuppress(t *testing.T) {
	cfg := board.DefaultFileConfig()
	cfg.Board.OwnerAudit.Enabled = true
	state := ownerAuditCommandState()
	ownerAuditCommandReview(&state, "2026-01-02T03-04-05.006Z_pid123_abcd1234", 1)
	ownerAuditCommandMessage(&state, "proposal", "quality", format.KindQuestion, ownerAuditCommandNow.Add(-time.Hour), []string{"quality-proposal"})
	ownerAuditCommandMessage(&state, "proposal-answer", "quality", format.KindDecision, ownerAuditCommandNow.Add(-time.Minute), []string{"done"}, "proposal")
	decision, batch := state.OwnerAuditGate(cfg.Board, ownerAuditCommandNow)
	if !decision.Due || batch.ReviewedEvent == "" {
		t.Fatalf("answered quality question: gate = %+v, batch = %#v", decision, batch)
	}
}

func TestOwnerAuditCooldownExpiresAfterSevenDays(t *testing.T) {
	for _, declined := range []bool{false, true} {
		cfg := board.DefaultFileConfig()
		cfg.Board.OwnerAudit.Enabled = true
		state := ownerAuditCommandState()
		ownerAuditCommandReview(&state, "2026-01-02T03-04-05.006Z_pid123_abcd1234", 1)
		ownerAuditCommandMessage(&state, "batch", "audit", format.KindQuestion, ownerAuditCommandNow.Add(-8*24*time.Hour), []string{board.OwnerAuditLabel})
		labels := []string{"done"}
		if declined {
			labels = []string{board.OwnerAuditDeclinedLabel, "done"}
		}
		ownerAuditCommandMessage(&state, "answer", "audit", format.KindDecision, ownerAuditCommandNow.Add(-8*24*time.Hour).Add(time.Hour), labels, "batch")
		decision, batch := state.OwnerAuditGate(cfg.Board, ownerAuditCommandNow)
		if !decision.Due || batch.ReviewedEvent == "" {
			t.Fatalf("declined=%v: gate = %+v, batch=%#v; want due after seven days", declined, decision, batch)
		}
	}
}

func TestOwnerAuditGateRequiresLabeledValidContext(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels []string
		mutate func(*board.Message)
	}{
		{name: "unlabeled context"},
		{name: "invalid context", labels: []string{board.OwnerAuditLabel}, mutate: func(message *board.Message) {
			message.Context = map[string]any{"owner_audit": map[string]any{}}
		}},
		{name: "wrong session", labels: []string{board.OwnerAuditLabel}, mutate: func(message *board.Message) {
			message.Session = "other"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := board.DefaultFileConfig()
			cfg.Board.OwnerAudit.Enabled = true
			state := ownerAuditCommandState()
			ownerAuditCommandReview(&state, "2026-01-02T03-04-05.006Z_pid123_abcd1234", 1)
			ownerAuditCommandMessage(&state, "batch", "audit", format.KindQuestion, ownerAuditCommandNow.Add(-time.Hour), tc.labels)
			message := state.Messages["fleet#batch"]
			if message.Context == nil {
				batch, ok := state.SelectOwnerAuditBatch(1)
				if !ok {
					t.Fatal("fixture has no owner-audit batch")
				}
				message.Context = batch.Context()
			}
			if tc.mutate != nil {
				tc.mutate(&message)
			}
			state.Messages["fleet#batch"] = message
			decision, batch := state.OwnerAuditGate(cfg.Board, ownerAuditCommandNow)
			if !decision.Due || batch.ReviewedEvent == "" {
				t.Fatalf("invalid audit question suppressed a valid batch: %+v, %#v", decision, batch)
			}
		})
	}
}

// Review #2168 F2: the owner copy, not the first exported session, owes the answer.
func TestOwnerAuditGateFindsOwnerCopyWhenLeadSortsFirst(t *testing.T) {
	cfg := board.DefaultFileConfig()
	cfg.Board.OwnerAudit.Enabled = true
	state := ownerAuditCommandState()
	state.Input.Results[0].Result.Roster = append(state.Input.Results[0].Result.Roster, board.RosterEntry{Session: "alpha", Handle: "lead", Role: "lead"})
	ownerAuditCommandReview(&state, "2026-01-02T03-04-05.006Z_pid123_abcd1234", 1)
	review := state.Messages["fleet#2026-01-02T03-04-05.006Z_pid123_abcd1234"]
	review.Root, review.Session = "alpha", "alpha"
	state.Messages[review.Key] = review
	batch, ok := state.SelectOwnerAuditBatch(1)
	if !ok {
		t.Fatal("fixture has no owner-audit batch")
	}
	state.Messages["fleet#batch"] = board.Message{Namespace: "fleet", Root: "alpha", Session: "alpha", Key: "fleet#batch", ID: "batch", Thread: "audit",
		Kind: format.KindQuestion, From: "lead", To: []string{"user"}, Created: ownerAuditCommandNow.Add(-time.Hour).Format(time.RFC3339), Labels: []string{board.OwnerAuditLabel}, Context: batch.Context(),
		Copies: []board.MessageCopy{{Root: "alpha", Session: "alpha", Agents: []string{"lead"}}, {Root: "owner", Session: "owner", Agents: []string{"user"}}}}
	decision, _ := state.OwnerAuditGate(cfg.Board, ownerAuditCommandNow)
	if decision.Due || decision.Reason != "open_batch" {
		t.Fatalf("open owner copy did not suppress a new batch: %+v", decision)
	}
	for _, roster := range [][]board.RosterEntry{nil, {{Session: "alpha", Handle: "lead", Role: "lead"}, {Session: "alpha", Handle: "second", Role: "lead"}}} {
		state.Input.Results[0].Result.Roster = roster
		decision, _ := state.OwnerAuditGate(cfg.Board, ownerAuditCommandNow)
		if decision.Due || decision.Reason != "open_batch" {
			t.Fatalf("roster %v let an open audit bypass the gate: %+v", roster, decision)
		}
	}
}

// Review #2168 R2: an unusable session must not receive a new proposal.
func TestOwnerAuditGateDoesNotOfferWithoutUniqueLead(t *testing.T) {
	for _, roster := range [][]board.RosterEntry{nil, {{Session: "", Handle: "lead", Role: "lead"}, {Session: "", Handle: "second", Role: "lead"}}} {
		cfg := board.DefaultFileConfig()
		cfg.Board.OwnerAudit.Enabled = true
		state := ownerAuditCommandState()
		state.Input.Results[0].Result.Roster = roster
		ownerAuditCommandReview(&state, "2026-01-02T03-04-05.006Z_pid123_abcd1234", 1)
		decision, batch := state.OwnerAuditGate(cfg.Board, ownerAuditCommandNow)
		if decision.Due || decision.Reason != "no_findings" || batch.ReviewedEvent != "" {
			t.Fatalf("roster %v produced an unusable batch: %+v, %#v", roster, decision, batch)
		}
	}
}

func TestRetroOwnerAuditCooldownDeclinedAndSuppression(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		setup  func(*board.Snapshot)
	}{
		{"cooldown", "cooldown", func(state *board.Snapshot) {
			ownerAuditCommandMessage(state, "batch", "audit", format.KindQuestion, ownerAuditCommandNow.Add(-time.Hour), []string{board.OwnerAuditLabel})
			ownerAuditCommandMessage(state, "answer", "audit", format.KindStatus, ownerAuditCommandNow.Add(-time.Minute), []string{"done"}, "batch")
		}},
		{"declined batch", "declined_batch", func(state *board.Snapshot) {
			ownerAuditCommandMessage(state, "batch", "audit", format.KindQuestion, ownerAuditCommandNow.Add(-time.Hour), []string{board.OwnerAuditLabel})
			ownerAuditCommandMessage(state, "answer", "audit", format.KindDecision, ownerAuditCommandNow.Add(-time.Minute), []string{board.OwnerAuditDeclinedLabel, "done"}, "batch")
		}},
		{"open batch", "open_batch", func(state *board.Snapshot) {
			ownerAuditCommandMessage(state, "batch", "audit", format.KindQuestion, ownerAuditCommandNow.Add(-time.Hour), []string{board.OwnerAuditLabel})
		}},
		{"quality proposal", "open_quality_question", func(state *board.Snapshot) {
			ownerAuditCommandMessage(state, "proposal", "quality", format.KindQuestion, ownerAuditCommandNow.Add(-time.Hour), []string{"quality-proposal"})
		}},
		{"quality loop", "open_quality_question", func(state *board.Snapshot) {
			ownerAuditCommandMessage(state, "quality-alarm", "quality", format.KindQuestion, ownerAuditCommandNow.Add(-time.Hour), []string{"quality-loop"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := board.DefaultFileConfig()
			cfg.Board.OwnerAudit.Enabled = true
			state := ownerAuditCommandState()
			ownerAuditCommandReview(&state, "2026-01-02T03-04-05.006Z_pid123_abcd1234", 1)
			tc.setup(&state)
			code, reason := runOwnerAuditCommand(t, state, cfg, false)
			if code != 3 || reason != tc.reason {
				t.Fatalf("gate = %d, %q; want %q", code, reason, tc.reason)
			}
		})
	}
}
