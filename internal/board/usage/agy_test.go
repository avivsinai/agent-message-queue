package usage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadAgyModelObservationsTurnsAndCheckpointResume(t *testing.T) {
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	mappedID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	otherID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

	mappedPath := filepath.Join(home, "brain", mappedID, ".system_generated", "logs", "transcript.jsonl")
	otherPath := filepath.Join(home, "brain", otherID, ".system_generated", "logs", "transcript.jsonl")
	for _, p := range []string{mappedPath, otherPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	initial := "" +
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-10T10:00:00Z","content":": AMQ doorbell run amq drain --for-turn then act on actionable mail"}` + "\n" +
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-10T10:00:05Z","model":"gemini-4-neon-high","input_tokens":1000,"cache_read_tokens":500,"output_tokens":200}` + "\n" +
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"ERROR","created_at":"2026-12-10T10:00:10Z","model":"gemini-4-error-skip"}` + "\n" +
		`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-10T10:00:12Z","content":"tool output"}` + "\n" +
		`{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-10T10:05:00Z","content":"check status"}` + "\n" +
		`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-10T10:05:05Z","model":"gemini-4-pro","input_tokens":400,"cache_read_tokens":100,"output_tokens":50}` + "\n"
	if err := os.WriteFile(mappedPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	otherContent := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-10T10:00:05Z","model":"other-project-model","input_tokens":999,"output_tokens":99}` + "\n"
	if err := os.WriteFile(otherPath, []byte(otherContent), 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := now.Add(-5 * time.Minute)
	for _, p := range []string{mappedPath, otherPath} {
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	mapping := Mapping{
		{Harness: Agy, ID: mappedID}: {Session: "session1", Handle: "agy"},
	}
	cfg := Config{
		Homes:  map[string][]string{Agy: {home}},
		Prices: shipped,
	}
	var reader Reader
	report := reader.Read(cfg, now, []string{filepath.Join(home, "repo")}, mapping)
	if len(report.Accounts) != 1 {
		t.Fatalf("len(Accounts) = %d, want 1", len(report.Accounts))
	}
	acct := report.Accounts[0]
	if acct.Partial() {
		t.Fatalf("account is partial: %+v", acct)
	}
	if len(acct.Sessions) != 1 || acct.Sessions[0].ID != mappedID {
		t.Fatalf("Sessions = %+v, want only mapped session %s", acct.Sessions, mappedID)
	}
	obs := report.ModelObservations(mapping)
	if len(obs) != 2 || obs[0].Model != "gemini-4-neon-high" || obs[1].Model != "gemini-4-pro" {
		t.Fatalf("ModelObservations = %+v, want [gemini-4-neon-high, gemini-4-pro]", obs)
	}
	turns := acct.Sessions[0].Turns(now.Add(-3*time.Hour), now)
	if turns == nil || turns.Doorbell.Turns != 1 || turns.Owner.Turns != 1 {
		t.Fatalf("Turns = %+v, want 1 doorbell and 1 owner turn", turns)
	}

	// Append a new step and verify incremental Reader checkpointing picks it up
	// without duplicating earlier steps.
	f, err := os.OpenFile(mappedPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	appended := `{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-10T11:00:00Z","model":"gemini-4-pro","input_tokens":200,"cache_read_tokens":50,"output_tokens":25}` + "\n"
	if _, err := f.WriteString(appended); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	report2 := reader.Read(cfg, now, []string{filepath.Join(home, "repo")}, mapping)
	if report2.Accounts[0].Partial() {
		t.Fatalf("resumed account is partial: %+v", report2.Accounts[0])
	}
	if got := len(report2.Accounts[0].Sessions[0].events); got != 3 {
		t.Fatalf("resumed event count = %d, want 3", got)
	}
}

// Regression test for PR #2194: a completed PLANNER_RESPONSE without a model
// preserves its token counts and retires stale model evidence, and a USER_INPUT
// whose content is "PLANNER_RESPONSE" still counts as an owner turn.
func TestReadAgyMissingModelRetiresPriorModelAndPreservesPrompt(t *testing.T) {
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	mappedID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	mappedPath := filepath.Join(home, "brain", mappedID, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(mappedPath), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	content := "" +
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-10T10:00:00Z","content":": AMQ doorbell run amq drain --for-turn then act on actionable mail"}` + "\n" +
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-10T10:00:05Z","model":"gemini-4-neon-high","input_tokens":1000,"cache_read_tokens":500,"output_tokens":200}` + "\n" +
		`{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-10T10:05:00Z","content":"PLANNER_RESPONSE"}` + "\n" +
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-10T10:05:05Z","model":"","input_tokens":400,"cache_read_tokens":100,"output_tokens":50}` + "\n"
	if err := os.WriteFile(mappedPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := now.Add(-5 * time.Minute)
	if err := os.Chtimes(mappedPath, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	mapping := Mapping{
		{Harness: Agy, ID: mappedID}: {Session: "session1", Handle: "agy"},
	}
	cfg := Config{Homes: map[string][]string{Agy: {home}}, Prices: shipped}
	var reader Reader
	report := reader.Read(cfg, now, []string{filepath.Join(home, "repo")}, mapping)
	if len(report.Accounts) != 1 || report.Accounts[0].Partial() {
		t.Fatalf("accounts = %+v", report.Accounts)
	}
	sess := report.Accounts[0].Sessions[0]
	if got := len(sess.events); got != 2 {
		t.Fatalf("event count = %d, want 2 (preserve counts for model-less DONE response)", got)
	}
	if sess.events[1].In != 400 || sess.events[1].CacheRead != 100 || sess.events[1].Out != 50 {
		t.Fatalf("model-less response counts = %+v, want 400/100/50", sess.events[1].Counts)
	}
	obs := report.ModelObservations(mapping)
	if len(obs) != 2 || obs[0].Model != "gemini-4-neon-high" || obs[1].Model != "" {
		t.Fatalf("ModelObservations = %+v, want [gemini-4-neon-high, \"\"]", obs)
	}
	turns := sess.Turns(now.Add(-3*time.Hour), now)
	if turns == nil || turns.Doorbell.Turns != 1 || turns.Owner.Turns != 1 {
		t.Fatalf("Turns = %+v, want 1 doorbell and 1 owner turn", turns)
	}
}
