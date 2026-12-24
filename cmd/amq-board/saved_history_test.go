package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// Regression for agent-message-queue-x709: only serve attached the saved
// history, so the terminal cost view said "history disabled" with collected
// history on disk and the JSON outputs left machine_history out.
func TestOneShotCostReadsSavedMachineHistory(t *testing.T) {
	exe := buildAnswerCLI(t)
	userHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", userHome)
	t.Setenv("USERPROFILE", userHome)
	home, err := amqhome.EnsureDir()
	if err != nil {
		t.Fatal(err)
	}
	fixture := newAnswerFixtureMode(t, exe, "", false, true, "")
	testenv.ClearSessionRouting()
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	t.Setenv("AM_ME", thread.HumanHandle)
	t.Setenv("PATH", filepath.Dir(exe)+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(fixture.projectDir)
	read := func(args ...string) string {
		t.Helper()
		before := modelCostTree(t, home)
		code := 0
		output := captureTestStdout(t, func() { code = run(args) })
		if code != 0 {
			t.Fatalf("amq-board %v = %d: %s", args, code, output)
		}
		if after := modelCostTree(t, home); !reflect.DeepEqual(after, before) {
			t.Fatalf("amq-board %v changed the user store", args)
		}
		return output
	}

	if text := read("--view", "cost"); strings.Contains(text, "history disabled") || !strings.Contains(text, "no history is saved yet, amq-board sync --watch collects it") {
		t.Fatalf("cost view before the first collection:\n%s", text)
	}

	files, err := usagecache.Open()
	if err != nil {
		t.Fatal(err)
	}
	history, err := files.History()
	if err != nil {
		t.Fatal(err)
	}
	store := history.(edge.HistoryViewPersistence)
	now := time.Now().UTC()
	if err := store.SaveJournal(edge.Journal{HistoryPublish: &edge.HistoryPublishAttempt{At: now.Add(-3 * boardusage.HistoryPublishInterval)}}); err != nil {
		t.Fatal(err)
	}
	if text := read("--view", "cost"); !strings.Contains(text, "stale; no history is saved yet, amq-board sync --watch collects it") || !strings.Contains(text, "publication overdue") || strings.Contains(text, " old, STALE") {
		t.Fatalf("cost view with an old attempt and no saved view:\n%s", text)
	}
	cost := 6.2
	data, err := boardusage.EncodeHistoryView(boardusage.HistoryViewSnapshot{Schema: boardusage.HistoryViewSchema, SourceTime: now, ErrorCodes: []string{},
		Merge: boardusage.HistoryMerge{Stats: boardusage.HistoryMergeStats{Revision: 1, Rows: 1}, Buckets: []boardusage.HistoryBucket{{
			Time: now.Add(-time.Hour), Model: "generic-model", Harness: boardusage.Claude, Session: historyPrivateSession, Cwd: historyPrivateSource,
			CostKind: boardusage.ListPrice, Counts: boardusage.Counts{In: 2_000_000, Out: 100_000, Cost: &cost, CostKind: boardusage.ListPrice}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveHistoryView(data); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJournal(edge.Journal{
		History:        &edge.HistoryPass{State: "complete", FilesDiscovered: 1, FilesRead: 1, StartedAt: now, FinishedAt: now, ErrorCodes: []string{}},
		HistoryPublish: &edge.HistoryPublishAttempt{At: now},
	}); err != nil {
		t.Fatal(err)
	}
	if text := read("--view", "cost"); !strings.Contains(text, "2.1M tokens; $6.20 (list-price equivalent); last complete") {
		t.Fatalf("cost view lost the saved machine total:\n%s", text)
	}
	machine := func(args ...string) board.MachineHistory {
		t.Helper()
		output := read(args...)
		if strings.Contains(output, historyPrivateSession) || strings.Contains(output, historyPrivateSource) {
			t.Fatalf("amq-board %v printed private history attribution", args)
		}
		var got struct {
			History *board.MachineHistory `json:"machine_history"`
		}
		if err := json.Unmarshal([]byte(output), &got); err != nil {
			t.Fatal(err)
		}
		if got.History == nil {
			t.Fatalf("amq-board %v left machine_history out", args)
		}
		return *got.History
	}
	for _, args := range [][]string{{"--json"}, {"--view", "cost", "--json"}} {
		if got := machine(args...); got.State != "last complete" || got.CostUSD == nil || *got.CostUSD != cost {
			t.Fatalf("amq-board %v machine history = %+v", args, got)
		}
	}

	if err := os.WriteFile(filepath.Join(home, "usage", "history-v1", "view.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := machine("--view", "cost", "--json"); !got.Enabled || got.State != "failed" || got.PublicationErrorCode != "cache_read" || got.CostUSD != nil {
		t.Fatalf("damaged saved view = %+v", got)
	}
}
