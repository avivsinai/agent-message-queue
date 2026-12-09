package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Exercise flag parsing, project routing, the persisted publication and the
// comparison envelope together. A new complete-history baseline cannot cover
// either hour before it, so this real command path must not report zeroes.
func TestRetroCompareReadsNewHistoryBaseline(t *testing.T) {
	exe := buildAnswerCLI(t)
	fixture := newAnswerFixtureMode(t, exe, "", false, true, "")
	testenv.ClearSessionRouting()
	t.Setenv("AM_ME", thread.HumanHandle)
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	bin := t.TempDir()
	if err := os.Symlink(exe, filepath.Join(bin, "amq")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	initial, err := fixture.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	observed := time.Now().UTC()
	published, err := fixture.store.CommitState(t.Context(), board.Acquisition{
		ProjectID: initial.ProjectID,
		Input: board.Input{Dir: fixture.projectDir, Now: observed, Results: []board.NamedResult{
			{Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: observed}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if published.HistoryBaseline.IsZero() {
		t.Fatal("first complete history has no persisted baseline")
	}
	t.Chdir(fixture.projectDir)
	code := 0
	output := captureTestStdout(t, func() {
		code = run([]string{"retro", "--compare", "--since", "1h", "--json"})
	})
	if code != 0 {
		t.Fatalf("retro compare = %d", code)
	}
	var envelope struct {
		Schema string `json:"schema"`
		board.RetroComparison
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != board.RetroComparisonSchema || envelope.Seats != nil {
		t.Fatalf("unexpected comparison envelope: %s", output)
	}
	comparison := envelope.RetroComparison
	if !comparison.HistoryBaseline.Equal(published.HistoryBaseline) {
		t.Fatalf("published baseline %s moved to %s", published.HistoryBaseline, comparison.HistoryBaseline)
	}
	if !comparison.Current.Since.Before(comparison.HistoryBaseline) || !comparison.Previous.Since.Before(comparison.HistoryBaseline) {
		t.Fatalf("new baseline unexpectedly covers an earlier window: %+v", comparison)
	}
	for name, window := range map[string]board.RetroWindow{"current": comparison.Current, "previous": comparison.Previous} {
		if window.Covered || window.Retro != nil || window.UnknownCode != "history_before_baseline" {
			t.Errorf("%s window fabricated measurements: %+v", name, window)
		}
		if window.Until.Sub(window.Since) != time.Hour {
			t.Errorf("%s window length = %s, want 1h", name, window.Until.Sub(window.Since))
		}
	}
	if !comparison.Previous.Until.Equal(comparison.Current.Since) {
		t.Fatalf("windows are not adjacent: %+v", comparison)
	}
}
