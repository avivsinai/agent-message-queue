package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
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

func modelsCommandSource(t *testing.T, report board.ModelsReport) modelsReportSource {
	t.Helper()
	return func(_ board.Snapshot, since, now time.Time) (board.ModelsReport, error) {
		if !since.Equal(report.Window.Since) || !now.Equal(report.Window.Until) {
			t.Fatalf("source window = [%s, %s), report = %+v", since, now, report.Window)
		}
		return report, nil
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
	for _, want := range []string{"example/large (team alpha, size all)", "Quality change: example/large X1 · 75% (n=40) -> 29.2% (n=24)", "verified true"} {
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
	if got.Schema != 1 || got.QualityChange == nil || got.QualityChange.Current.Rate == nil || *got.QualityChange.Current.Rate != 7.0/24.0 {
		t.Fatalf("models JSON = %s", output)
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
				if code := modelsPublishedAt(opts, test.state, cfg, board.Freshness{}, report.Window.Until, modelsCommandSource(t, report)); code != test.want {
					t.Fatalf("gate exit = %d, want %d", code, test.want)
				}
			})
			if !strings.Contains(output, test.wantText) {
				t.Fatalf("gate output lacks %q: %s", test.wantText, output)
			}
		})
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
