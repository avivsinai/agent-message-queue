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
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func retroFixSends(t *testing.T, f *answerFixture) []thread.Entry {
	t.Helper()
	raw := f.run("thread", "--root", f.store.BaseRoot, "--id", "p2p/user__worker", "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestRetroAssignDeliversTypedTodoAndRefusesDuplicate(t *testing.T) {
	exe := buildAnswerCLI(t)
	f := newAnswerFixtureMode(t, exe, "", false, true, "")
	testenv.ClearSessionRouting()
	t.Setenv("AM_ME", thread.HumanHandle)
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	bin := t.TempDir()
	if err := os.Symlink(exe, filepath.Join(bin, "amq")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(f.projectDir)

	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	state.HistoryBaseline = time.Now().UTC().Add(-15 * 24 * time.Hour)
	raw, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(f.store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	code := 0
	out, trace := captureTestOutput(t, func() {
		code = run([]string{"retro", "--assign", "closed", "--target", "2", "--owner", "worker"})
	})
	if code != 0 {
		t.Fatalf("first assignment = %d, stderr=%s", code, trace)
	}
	sent := retroFixSends(t, f)
	if len(sent) != 1 || sent[0].Kind != "todo" || !slices.Contains(sent[0].Labels, board.RetroFixEvent) {
		t.Fatalf("assigned request = %+v", sent)
	}
	fix, err := board.ParseRetroFix(sent[0].Context)
	if err != nil {
		t.Fatal(err)
	}
	request, err := newRetroFixRequest("worker", fix, time.Now())
	if err != nil || !board.ValidateOwnerSend(request) {
		t.Fatalf("new assignment request is invalid: %v", err)
	}
	if err != nil || fix.Period != 14*24*time.Hour || fix.Target != 2 || fix.BaselineSince.IsZero() || fix.Started.IsZero() {
		t.Fatalf("typed fix = %+v, %v", fix, err)
	}
	if !strings.Contains(out, "baseline") || !strings.Contains(out, sent[0].ID) {
		t.Fatalf("assignment output = %q", out)
	}

	code = 0
	_, duplicateText := captureTestOutput(t, func() {
		code = run([]string{"retro", "--assign", "closed", "--target", "2", "--owner", "worker", "--window", "1h"})
	})
	if code == 0 || len(retroFixSends(t, f)) != 1 || !strings.Contains(duplicateText, sent[0].ID) {
		t.Fatalf("duplicate: code %d, stderr %s", code, duplicateText)
	}
	state, err = f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	id, err := openRetroFix(state, time.Now(), "closed", "")
	if err != nil || id != sent[0].ID {
		t.Fatalf("duplicate identity = %q, %v", id, err)
	}
	raw, _ = json.Marshal(sent[0].Context)
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved["event"] != "retro-fix" || saved["window_seconds"] != float64(14*24*3600) {
		t.Fatalf("published context = %#v", saved)
	}
	period, _ := time.ParseDuration("1h")
	_, stale := assignRetroFix(t.Context(), f.store, f.env, state, "closed", 2, "worker", "", period, board.DefaultConfig(), func(context.Context) bool { return true })
	if !strings.Contains(stale.Reason, "open retro-fix") || len(retroFixSends(t, f)) != 1 {
		t.Fatalf("stale caller sent another fix: %+v", stale)
	}
	f.run("reply", "--root", f.store.BaseRoot, "--me", "worker", "--id", sent[0].ID, "--kind", "status", "--labels", "done", "--body", "Closed normally")
	if code := runSync(nil); code != 0 {
		t.Fatalf("refresh after close = %d", code)
	}
	state, err = f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	reports := state.RetroFixReports(fix.Started, time.Now(), board.DefaultConfig(), time.Now())
	if len(reports) != 1 || reports[0].Status != "unknown" || reports[0].Code != "incomplete_window" {
		t.Fatalf("ordinary close without typed proof = %+v", reports)
	}
}

func TestRetroAssignIgnoresClosedMalformedFix(t *testing.T) {
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	fix := board.Message{Namespace: "/base", Key: "/base#bad-fix", Root: "/base", ID: "bad-fix",
		Copies: []board.MessageCopy{{Root: "/base", Agents: []string{"user", "worker"}}},
		Thread: "p2p/user__worker", Subject: "fix", Kind: "todo", From: "user", To: []string{"worker"},
		Created: at.Format(time.RFC3339Nano), Labels: []string{board.RetroFixEvent}, Context: map[string]any{"event": board.RetroFixEvent}}
	close := board.Message{Namespace: "/base", Key: "/base#bad-close", Root: "/base", ID: "bad-close",
		Copies: []board.MessageCopy{{Root: "/base", Agents: []string{"user", "worker"}}},
		Thread: fix.Thread, Subject: "done", Kind: "status", From: "worker", To: []string{"user"}, Refs: []string{fix.ID},
		Created: at.Add(time.Minute).Format(time.RFC3339Nano), Labels: []string{"done"}}
	state := board.Snapshot{Messages: map[string]board.Message{fix.Key: fix, close.Key: close},
		Input: board.Input{Results: []board.NamedResult{{Name: "amq-history", Result: board.Result{Status: board.StatusOK}}}}}
	reports := state.RetroFixReports(time.Time{}, time.Time{}, board.DefaultConfig(), at.Add(time.Hour))
	if len(reports) != 1 || !reports[0].Closed || reports[0].Code != "invalid_metadata" {
		t.Fatalf("closed malformed fixture = %+v", reports)
	}
	if id, err := openRetroFix(state, at.Add(time.Hour), "closed", ""); err != nil || id != "" {
		t.Fatalf("closed malformed fix blocked assignment = %q, %v", id, err)
	}
	delete(state.Messages, close.Key)
	if _, err := openRetroFix(state, at.Add(time.Hour), "closed", ""); err == nil {
		t.Fatal("open malformed fix did not block duplicate assignment")
	}
}

func TestRetroAssignRejectsBadArgumentsBeforeRefresh(t *testing.T) {
	if _, err := parseRetroAssign("median_wait", "3", "worker", "", "14d", false); err == nil {
		t.Fatal("ambiguous metric accepted")
	}
	if _, err := parseRetroAssign("seat_done_median", "3", "worker", "", "14d", false); err == nil {
		t.Fatal("seat metric without seat accepted")
	}
	if _, err := parseRetroAssign("owner_wait_total", "3", "worker", "you", "14d", false); err == nil {
		t.Fatal("fleet owner wait with a seat accepted")
	}
	if _, err := parseRetroAssign("closed", "1.5", "worker", "", "14d", false); err == nil {
		t.Fatal("fractional closure target accepted")
	}
	if _, err := parseRetroAssign("closed", "2", "worker", "", "500ms", false); err == nil {
		t.Fatal("fractional-second window would not survive typed parsing")
	}
}
