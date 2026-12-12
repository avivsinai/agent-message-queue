package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func modelsCommandReport(t *testing.T) board.ModelsReport {
	t.Helper()
	data, err := os.ReadFile("../../internal/board/testdata/models.json")
	if err != nil {
		t.Fatal(err)
	}
	var report board.ModelsReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func modelsCommandChange(report board.ModelsReport) board.Message {
	started := report.Window.Since
	message := retroCommandMessage("change", "todo", "quality", "alice", []string{"bob"}, "s1", started)
	message.Labels = []string{"quality-change"}
	message.Context = map[string]any{
		"event": "quality-change", "model": "example/large", "miss": "X1",
		"template": "templates/coder.md", "edit": "Require a failing test before the fix.",
		"baseline_rate": 0.75, "baseline_n": 40,
		"baseline_since": started.Add(-7 * 24 * time.Hour).Format(time.RFC3339),
		"baseline_until": started.Format(time.RFC3339), "started": started.Format(time.RFC3339),
		"window_seconds": 604800.0,
	}
	return message
}

func modelsCommandSnapshot(messages ...board.Message) board.Snapshot {
	byKey := map[string]board.Message{}
	for _, message := range messages {
		byKey[message.Key] = message
	}
	return board.Snapshot{
		Generation: 1, ProjectID: "example", PublishedAt: time.Date(2026, 12, 9, 21, 0, 0, 0, time.UTC),
		Input:    board.Input{Results: []board.NamedResult{{Name: "amq-history", Result: board.Result{Status: board.StatusOK}}}},
		Messages: byKey,
	}
}

func modelsCommandAt(report board.ModelsReport, opts modelsOptions) time.Time {
	if opts.gate == "audit" || opts.tasks {
		period := report.Window.Until.Sub(report.Window.Since)
		return report.Window.Until.UTC().Truncate(period).Add(time.Second)
	}
	return report.Window.Until
}

func modelsCommandSourceAtOptions(t *testing.T, report board.ModelsReport, opts modelsOptions) modelsHistorySource {
	t.Helper()
	if opts.gate == "audit" {
		report = modelsCommandCompleteWindow(report)
	}
	return modelsCommandSource(t, report)
}

func modelsCommandCompleteWindow(report board.ModelsReport) board.ModelsReport {
	period := report.Window.Until.Sub(report.Window.Since)
	until := report.Window.Until.UTC().Truncate(period)
	report.Window.Since = until.Add(-period)
	report.Window.Until = until
	return report
}

func modelsCommandCompleteReport(t *testing.T) board.ModelsReport {
	t.Helper()
	return modelsCommandCompleteWindow(modelsCommandReport(t))
}

func modelsCommandTasks(report board.ModelsReport, count int) []board.ModelTask {
	tasks := make([]board.ModelTask, 0, count)
	size := "M"
	for i := 0; i < count; i++ {
		verdict := "pass"
		final, rounds := "pass", 1
		if i%5 == 4 {
			verdict, final, rounds = "fix", "takeover", 2
		}
		at := report.Window.Since.Add(time.Duration(i) * time.Minute)
		tasks = append(tasks, board.ModelTask{
			Task: fmt.Sprintf("fixture-%02d", i), Model: "example/large", ModelStatus: board.ModelConfirmed,
			ModelReason: "fixture", RepoLabel: "example-repo", Size: &size, DeliveredAt: &at, FirstVerdict: &verdict,
			FinalVerdict: &final, SettledAt: &at, Rounds: rounds,
		})
	}
	return tasks
}

func modelsCommandSource(t *testing.T, report board.ModelsReport) modelsHistorySource {
	t.Helper()
	history := board.ModelHistory{Report: report, Tasks: modelsCommandTasks(report, 20), Findings: []board.ModelFinding{}}
	return modelsCommandHistorySource(t, history)
}

func modelsCommandHistorySource(t *testing.T, history board.ModelHistory) modelsHistorySource {
	t.Helper()
	window := history.Report.Window
	return func(_ board.Snapshot, since, now time.Time) (board.ModelHistory, error) {
		if !since.Equal(window.Since) || !now.Equal(window.Until) {
			t.Fatalf("source window = [%s, %s), report = %+v", since, now, window)
		}
		return history, nil
	}
}

func TestModelsPublishedUsesWallClockOnlyForFreshness(t *testing.T) {
	report := modelsCommandReport(t)
	state := modelsCommandSnapshot()
	wallNow := state.PublishedAt.Add(time.Minute)
	var got board.ModelsReport
	output := captureTestStdout(t, func() {
		if code := modelsPublishedAt(modelsOptions{since: "7d", json: true}, state, board.DefaultFileConfig(), board.Freshness{}, wallNow, modelsCommandSource(t, report)); code != 0 {
			t.Fatalf("fresh models exit = %d", code)
		}
	})
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Generated.Equal(state.PublishedAt) {
		t.Fatalf("report clock = %s, published = %s", got.Generated, state.PublishedAt)
	}

	state.PublishedAt = time.Now().Add(-72 * time.Hour)
	source := func(board.Snapshot, time.Time, time.Time) (board.ModelHistory, error) {
		t.Fatal("stale snapshot read model history")
		return board.ModelHistory{}, nil
	}
	if code := modelsPublishedAt(modelsOptions{since: "7d", json: true}, state, board.DefaultFileConfig(), board.Freshness{}, time.Now(), source); code != 1 {
		t.Fatalf("stale models exit = %d", code)
	}
}

func TestModelsPublishedTextAndJSONIncludeQualityChange(t *testing.T) {
	report := modelsCommandReport(t)
	state := modelsCommandSnapshot(modelsCommandChange(report))
	cfg := board.DefaultFileConfig()
	opts := modelsOptions{since: "7d"}
	text := captureTestStdout(t, func() {
		if code := modelsPublishedAt(opts, state, cfg, board.Freshness{}, report.Window.Until, modelsCommandSource(t, report)); code != 0 {
			t.Fatalf("models text exit = %d", code)
		}
	})
	for _, want := range []string{"example/large (team alpha, size all)", "Quality change: example/large X1 · unknown -> unknown", "Recorded baseline: 75% (30 findings / 40 settled tasks)", "Comparison unknown."} {
		if !strings.Contains(text, want) {
			t.Errorf("models text lacks %q:\n%s", want, text)
		}
	}

	opts.json = true
	output := captureTestStdout(t, func() {
		if code := modelsPublishedAt(opts, state, cfg, board.Freshness{}, report.Window.Until, modelsCommandSource(t, report)); code != 0 {
			t.Fatalf("models JSON exit = %d", code)
		}
	})
	var got board.ModelsReport
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != 1 || got.QualityChange == nil || got.QualityChange.Current.Rate != nil || got.QualityChange.Current.N != 0 || got.QualityChange.ReviewDue {
		t.Fatalf("models JSON = %s", output)
	}
}

func modelsCommandEntry(message board.Message) thread.Entry {
	return thread.Entry{ID: message.ID, Thread: message.Thread, From: message.From, To: message.To, Subject: message.Subject,
		Kind: message.Kind, Labels: message.Labels, Refs: message.Refs, Context: message.Context, Created: message.Created}
}

func TestModelsCommandReadsPublishedHistory(t *testing.T) {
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
	started := time.Now().UTC().Add(-14*24*time.Hour - 2*time.Hour).Truncate(time.Second)
	observed := started.Add(14*24*time.Hour + 2*time.Hour)
	if err := team.EnsureRecord(fixture.store.BaseRoot, team.Record{
		Schema: 1, Name: "example", Repo: fixture.projectDir, Session: "example", State: "open",
		SubjectDigest: "sha256:" + strings.Repeat("b", 64),
		Lead:          team.Seat{Handle: "example-lead", Program: "native-harness", Model: "review-model", Worktree: fixture.projectDir},
		Coders:        []team.Seat{{Handle: "example-1", Program: "native-harness", Model: "model-a", Worktree: fixture.projectDir}},
		CreatedUTC:    started.Add(-time.Hour).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	change := modelsCommandChange(board.ModelsReport{Window: board.ModelsWindow{Since: started}})
	change.Context["model"] = "model-a"
	entries := []thread.Entry{
		{ID: "delivery", Thread: "work/example", From: "example-1", To: []string{"example-lead"}, Kind: "handoff", Created: started.Add(10 * time.Minute).Format(time.RFC3339Nano),
			Labels: []string{"task:t-example"}, Context: map[string]any{"event": "delivered", "task": "t-example", "sha": strings.Repeat("a", 40), "size": "S"}},
		{ID: "review", Thread: "work/example", From: "example-lead", To: []string{"example-1"}, Kind: "review_response", Created: started.Add(20 * time.Minute).Format(time.RFC3339Nano),
			Labels: []string{"task:t-example"}, Context: map[string]any{"event": "reviewed", "task": "t-example", "verdict": "fix", "round": 1, "false_done": false,
				"findings": []any{map[string]any{"sev": "high", "miss": "X1", "in_brief": true}}}},
		{ID: "final-review", Thread: "work/example", From: "example-lead", To: []string{"example-1"}, Kind: "review_response", Created: started.Add(30 * time.Minute).Format(time.RFC3339Nano),
			Labels: []string{"task:t-example"}, Context: map[string]any{"event": "reviewed", "task": "t-example", "verdict": "pass", "round": 2, "false_done": false, "findings": []any{}}},
		{ID: "after-window", Thread: "work/after", From: "example-1", To: []string{"example-lead"}, Kind: "handoff", Created: started.Add(14*24*time.Hour + 30*time.Minute).Format(time.RFC3339Nano),
			Labels: []string{"task:t-after"}, Context: map[string]any{"event": "delivered", "task": "t-after", "sha": strings.Repeat("b", 40), "size": "S"}},
		modelsCommandEntry(change),
	}
	acquisition := board.Acquisition{
		ProjectID: initial.ProjectID,
		Input: board.Input{Dir: fixture.projectDir, Now: observed, Results: []board.NamedResult{
			{Name: "amq", Result: board.Result{Status: board.StatusOK, Roster: []board.RosterEntry{{Session: "example", Handle: "example-1", StartedAt: started.Add(-time.Hour)}}, ObservedAt: observed}},
			{Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: observed}},
		}},
	}
	for _, entry := range entries {
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(raw)
		hash := hex.EncodeToString(digest[:])
		acquisition.Messages = append(acquisition.Messages, board.MessageFromEntry(fixture.store.BaseRoot, filepath.Join(fixture.store.BaseRoot, "example"), "example", entry, hash))
		acquisition.Evidence = append(acquisition.Evidence, raw)
	}
	if _, err := fixture.store.CommitState(t.Context(), acquisition); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(os.Getenv("HOME"), ".amq")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, board.ConfigFile), []byte(`{"usage":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	beforeHome := modelCostTree(t, configDir)
	t.Chdir(fixture.projectDir)
	code := 0
	output := captureTestStdout(t, func() {
		code = run([]string{"models", "--json"})
	})
	if code != 0 {
		t.Fatalf("models command = %d: %s", code, output)
	}
	var report board.ModelsReport
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	changeReport := report.QualityChange
	if report.Schema != 1 || changeReport == nil || !changeReport.Current.Verified || changeReport.Current.Rate == nil ||
		*changeReport.Current.Rate != 1 || changeReport.Current.N != 1 || changeReport.TasksSinceStart != 1 || !changeReport.ReviewDue || !changeReport.Current.Until.Equal(started.Add(7*24*time.Hour)) {
		t.Fatalf("models command report = %s", output)
	}

	if afterHome := modelCostTree(t, configDir); !reflect.DeepEqual(afterHome, beforeHome) {
		t.Fatalf("models read changed HOME/.amq: before=%v after=%v", beforeHome, afterHome)
	}

	if err := os.MkdirAll(filepath.Join(fixture.projectDir, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.projectDir, ".amq", board.ConfigFile), []byte(`{"liveness_window":"1ns"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code = 0
	stderr := captureTestStderr(t, func() {
		code = runModels([]string{"--json"})
	})
	if code != 1 || !strings.Contains(stderr, "board snapshot is") {
		t.Fatalf("stale runModels = %d, stderr = %q", code, stderr)
	}
}

func TestModelsGateSuppressesTunerButNotAudit(t *testing.T) {
	report := modelsCommandReport(t)
	report.Models[0].ConfirmedN = &report.Models[0].Tasks.Delivered
	report.Models[0].Tagged[0].Count = 30
	cfg := board.DefaultFileConfig()
	openChange := modelsCommandSnapshot(modelsCommandChange(report))
	for _, test := range []struct {
		name, gate string
		state      board.Snapshot
		want       int
		wantText   string
	}{
		{name: "tuner due", gate: "tuner", state: modelsCommandSnapshot(), want: 0, wantText: "example/large X1 · 30 findings"},
		{name: "change holds tuner", gate: "tuner", state: openChange, want: 3, wantText: "open_quality_change"},
		{name: "audit remains due", gate: "audit", state: openChange, want: 0, wantText: "models --gate audit: due"},
	} {
		t.Run(test.name, func(t *testing.T) {
			output := captureTestStdout(t, func() {
				opts := modelsOptions{since: "7d", gate: test.gate}
				test.state.PublishedAt = modelsCommandAt(report, opts)
				if code := modelsPublishedAt(opts, test.state, cfg, board.Freshness{}, modelsCommandAt(report, opts), modelsCommandSourceAtOptions(t, report, opts)); code != test.want {
					t.Fatalf("gate exit = %d, want %d", code, test.want)
				}
			})
			if !strings.Contains(output, test.wantText) {
				t.Fatalf("gate output lacks %q: %s", test.wantText, output)
			}
		})
	}
}

func TestModelsTasksJSONIsOnlyFaceWithLocalRepoPath(t *testing.T) {
	report := modelsCommandCompleteReport(t)
	report.Models[0].ConfirmedN = &report.Models[0].Tasks.Delivered
	history := board.ModelHistory{Report: report, Tasks: modelsCommandTasks(report, 20), Findings: nil}
	path := "/private/projects/example-repo"
	history.Tasks[0].Repo = &path
	outside := report.Window.Since.Add(-time.Hour)
	history.Tasks = append(history.Tasks, board.ModelTask{Task: "outside-window", Model: "example/large", ModelStatus: board.ModelConfirmed, DeliveredAt: &outside})
	output := modelsCommandOutput(t, modelsOptions{since: "7d", tasks: true, json: true}, history)
	var got board.ModelHistory
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatal(err)
	}
	if got.Report.Schema != 1 || len(got.Tasks) != 20 || got.Tasks[0].Repo == nil || *got.Tasks[0].Repo != path {
		t.Fatalf("task JSON = %s", output)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(output), &fields); err != nil || fields["tasks"] == nil || fields["report"] == nil || string(fields["findings"]) != "[]" {
		t.Fatalf("task JSON must use snake_case history fields: %s", output)
	}
	for _, opts := range []modelsOptions{
		{since: "7d", json: true}, {since: "7d"}, {since: "7d", gate: "audit", json: true},
	} {
		if output := modelsCommandOutput(t, opts, history); strings.Contains(output, path) {
			t.Fatalf("non-task face exposed local repo path: %s", output)
		}
	}
}

func TestModelsInvalidEventDiagnosticsNameOnlyMessageIDs(t *testing.T) {
	for _, unknownCode := range []string{"invalid_event", "history_incomplete"} {
		t.Run(unknownCode, func(t *testing.T) {
			history := board.ModelHistory{Report: modelsCommandReport(t), Tasks: []board.ModelTask{}, Findings: []board.ModelFinding{}, Issues: []string{"bad-delivery: missing context", "bad-review: test detail", "third: another detail", "fourth: excluded"}, InvalidEvents: 4}
			history.Report.Window.Covered = false
			history.Report.Window.UnknownCode = unknownCode
			output, stderr := captureTestOutput(t, func() {
				if code := modelsPublishedAt(modelsOptions{since: "7d", json: true}, modelsCommandSnapshot(), board.DefaultFileConfig(), board.Freshness{}, history.Report.Window.Until, modelsCommandHistorySource(t, history)); code != 0 {
					t.Fatalf("invalid history report exit = %d", code)
				}
			})
			if !strings.Contains(stderr, "invalid model events: bad-delivery, bad-review, third") || strings.Contains(stderr, "test detail") || strings.Contains(stderr, "excluded") {
				t.Fatalf("invalid history diagnostics = %q", stderr)
			}
			var report board.ModelsReport
			if err := json.Unmarshal([]byte(output), &report); err != nil || report.Window.UnknownCode != unknownCode || strings.Contains(output, "bad-delivery") {
				t.Fatalf("diagnostics contaminated JSON: %s, err = %v", output, err)
			}
		})
	}
}

func TestModelsSampleMatchesDeterministicSampler(t *testing.T) {
	report := modelsCommandCompleteReport(t)
	history := board.ModelHistory{Report: report, Tasks: modelsCommandTasks(report, 20), Findings: []board.ModelFinding{}}
	validSize := "S"
	yesterday := report.Window.Since.Add(-time.Hour)
	verdict := "pass"
	extra := []board.ModelTask{
		{Task: "outside-window", Model: "example/large", ModelStatus: board.ModelConfirmed, DeliveredAt: &yesterday, FirstVerdict: &verdict},
		{Task: "opus-worker", Model: "claude-opus-5-5", ModelStatus: board.ModelConfirmed, Size: &validSize, DeliveredAt: history.Tasks[0].DeliveredAt, FirstVerdict: &verdict},
	}
	history.Tasks = append(history.Tasks, extra...)
	output := modelsCommandOutput(t, modelsOptions{since: "7d", tasks: true, sample: 20, auditor: "opus", json: true}, history)
	var got board.ModelHistory
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatal(err)
	}
	want, err := board.SampleTasks(modelsCommandTasks(report, 20), 20, report.Window, "opus")
	if err != nil || !reflect.DeepEqual(got.Tasks, want) {
		t.Fatalf("sample mismatch: got %+v, want %+v, err %v", got.Tasks, want, err)
	}
}

func TestModelsAuditGateHonorsAuditedFlags(t *testing.T) {
	report := modelsCommandCompleteReport(t)
	history := board.ModelHistory{Report: report, Tasks: modelsCommandTasks(report, 20), Findings: []board.ModelFinding{}}
	output := modelsCommandOutput(t, modelsOptions{since: "7d", gate: "audit", json: true}, history)
	var due board.ModelGateResult
	if err := json.Unmarshal([]byte(output), &due); err != nil || !due.Due {
		t.Fatalf("audit gate = %s, err = %v", output, err)
	}
	for i := range history.Tasks {
		history.Tasks[i].Audited = true
	}
	code := 0
	state := modelsCommandSnapshot()
	state.PublishedAt = report.Window.Until.Add(time.Second)
	output = captureTestStdout(t, func() {
		code = modelsPublishedAt(modelsOptions{since: "7d", gate: "audit", json: true}, state, board.DefaultFileConfig(), board.Freshness{}, report.Window.Until.Add(time.Second), modelsCommandHistorySource(t, history))
	})
	if code != 3 || !strings.Contains(output, `"reason":"window_audited"`) {
		t.Fatalf("audited window exit = %d, output = %s", code, output)
	}
}

func TestModelsCompleteWindowStabilizesSampleAndAudit(t *testing.T) {
	report := modelsCommandCompleteReport(t)
	history := board.ModelHistory{Report: report, Tasks: modelsCommandTasks(report, 20), Findings: []board.ModelFinding{}}
	sampleOpts := modelsOptions{since: "7d", tasks: true, sample: 20, auditor: "opus", json: true}
	at := report.Window.Until.Add(time.Second)
	sampleAt := func(now time.Time) string {
		return captureTestStdout(t, func() {
			state := modelsCommandSnapshot()
			state.PublishedAt = now
			if code := modelsPublishedAt(sampleOpts, state, board.DefaultFileConfig(), board.Freshness{}, now, modelsCommandHistorySource(t, history)); code != 0 {
				t.Fatalf("sample exit = %d", code)
			}
		})
	}
	if first, second := sampleAt(at), sampleAt(at.Add(5*time.Second)); first != second {
		t.Fatal("sample changed within one complete period")
	}
	for i := range history.Tasks {
		history.Tasks[i].Audited = true
	}
	for _, now := range []time.Time{at, at.Add(5 * time.Second)} {
		code := 0
		state := modelsCommandSnapshot()
		state.PublishedAt = now
		output := captureTestStdout(t, func() {
			code = modelsPublishedAt(modelsOptions{since: "7d", gate: "audit", json: true}, state, board.DefaultFileConfig(), board.Freshness{}, now, modelsCommandHistorySource(t, history))
		})
		if code != 3 || !strings.Contains(output, `"reason":"window_audited"`) {
			t.Fatalf("audited fixed period exit = %d, output = %s", code, output)
		}
	}
}

func TestModelsNilHistorySourceFails(t *testing.T) {
	stderr := captureTestStderr(t, func() {
		if code := modelsPublishedAt(modelsOptions{since: "7d"}, modelsCommandSnapshot(), board.DefaultFileConfig(), board.Freshness{}, modelsCommandReport(t).Window.Until, nil); code != 1 {
			t.Fatalf("nil history source exit = %d", code)
		}
	})
	if !strings.Contains(stderr, "model history collector is not linked") {
		t.Fatalf("nil history source stderr = %q", stderr)
	}
}

func TestModelsSampleErrorExitOne(t *testing.T) {
	report := modelsCommandCompleteReport(t)
	history := board.ModelHistory{Report: report, Tasks: modelsCommandTasks(report, 19), Findings: []board.ModelFinding{}}
	state := modelsCommandSnapshot()
	state.PublishedAt = report.Window.Until.Add(time.Second)
	stderr := captureTestStderr(t, func() {
		if code := modelsPublishedAt(modelsOptions{since: "7d", tasks: true, sample: 20, json: true}, state, board.DefaultFileConfig(), board.Freshness{}, report.Window.Until.Add(time.Second), modelsCommandHistorySource(t, history)); code != 1 {
			t.Fatalf("insufficient sample exit = %d", code)
		}
	})
	if !strings.Contains(stderr, "insufficient valid audit tasks") {
		t.Fatalf("insufficient sample stderr = %q", stderr)
	}
}

func TestModelsAuditGateExcludesAuditorModel(t *testing.T) {
	report := modelsCommandCompleteReport(t)
	history := board.ModelHistory{Report: report, Tasks: modelsCommandTasks(report, 20), Findings: []board.ModelFinding{}}
	for i := range history.Tasks {
		history.Tasks[i].Model = "claude-opus-5-5"
	}
	code := 0
	state := modelsCommandSnapshot()
	state.PublishedAt = report.Window.Until.Add(time.Second)
	output := captureTestStdout(t, func() {
		code = modelsPublishedAt(modelsOptions{since: "7d", gate: "audit", auditor: "opus", json: true}, state, board.DefaultFileConfig(), board.Freshness{}, report.Window.Until.Add(time.Second), modelsCommandHistorySource(t, history))
	})
	if code != 3 || !strings.Contains(output, `"reason":"insufficient_tasks"`) {
		t.Fatalf("self-audit gate exit = %d, output = %s", code, output)
	}
}

func TestModelsRejectsInvalidTaskOptions(t *testing.T) {
	for _, args := range [][]string{
		{"--tasks"}, {"--tasks", "--sample", "19", "--json"}, {"--sample", "20", "--json"}, {"--gate", "audit", "--tasks", "--json"},
	} {
		if code := runModels(args); code != 2 {
			t.Fatalf("models %v exit = %d, want 2", args, code)
		}
	}
}

func TestModelsOldBinaryRejectsPositionalModels(t *testing.T) {
	stderr := captureTestStderr(t, func() {
		if code := runModels([]string{"models"}); code != 2 {
			t.Fatalf("unexpected positional models exit = %d", code)
		}
	})
	if !strings.Contains(stderr, "unexpected arguments: models") {
		t.Fatalf("old binary stderr = %q", stderr)
	}
}

func modelsCommandOutput(t *testing.T, opts modelsOptions, history board.ModelHistory) string {
	t.Helper()
	now := modelsCommandAt(history.Report, opts)
	state := modelsCommandSnapshot()
	state.PublishedAt = now
	return captureTestStdout(t, func() {
		if code := modelsPublishedAt(opts, state, board.DefaultFileConfig(), board.Freshness{}, now, modelsCommandHistorySource(t, history)); code != 0 {
			t.Fatalf("models command exit = %d", code)
		}
	})
}

func TestModelsTunerGateJSONIncludesSelection(t *testing.T) {
	report := modelsCommandReport(t)
	report.Models[0].ConfirmedN = &report.Models[0].Tasks.Delivered
	report.Models[0].Tagged[0].Count = 30
	output := modelsCommandOutput(t, modelsOptions{since: "7d", gate: "tuner", json: true}, board.ModelHistory{Report: report, Tasks: []board.ModelTask{}, Findings: []board.ModelFinding{}})
	var got board.ModelGateResult
	if err := json.Unmarshal([]byte(output), &got); err != nil || !got.Due || got.Model != "example/large" || got.Miss != "X1" || got.Count != 30 {
		t.Fatalf("tuner gate JSON = %s, err = %v", output, err)
	}
}

func TestModelsHistoryErrorExitOne(t *testing.T) {
	source := func(board.Snapshot, time.Time, time.Time) (board.ModelHistory, error) {
		return board.ModelHistory{}, errors.New("history unavailable")
	}
	stderr := captureTestStderr(t, func() {
		if code := modelsPublishedAt(modelsOptions{since: "7d"}, modelsCommandSnapshot(), board.DefaultFileConfig(), board.Freshness{}, modelsCommandReport(t).Window.Until, source); code != 1 {
			t.Fatalf("history error exit = %d", code)
		}
	})
	if !strings.Contains(stderr, "history unavailable") {
		t.Fatalf("history error stderr = %q", stderr)
	}
}

func TestModelsRejectsUnknownGateBeforeReadingStore(t *testing.T) {
	stderr := captureTestStderr(t, func() {
		if code := runModels([]string{"--gate", "nightly"}); code != exitUsage {
			t.Fatalf("unknown gate exit = %d", code)
		}
	})
	if !strings.Contains(stderr, "--gate must be tuner or audit") {
		t.Fatalf("unknown gate stderr = %q", stderr)
	}
}
