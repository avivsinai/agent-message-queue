package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/wip"
)

func TestBoardMetricsExportsDynamicWIPWithoutTaskIDs(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	projectID := "project-" + strings.Repeat("a", 32)

	dec := wip.Decision{
		Version: wip.StateVersion,
		At:      now,
		Profile: wip.ProfileAggressive,
		Alpha:   0.75,
		Board: wip.Scope{
			Active:         4,
			Waiting:        2,
			Target:         5,
			W:              5.0,
			Headroom:       1,
			X:              0.40,
			Phase:          wip.PhaseCongested,
			Live:           true,
			CountedTaskIDs: []string{"secret-bead-1", "secret-bead-2"},
			Bottleneck: wip.SignalReading{
				Signal:   wip.SignalReviewWait,
				Active:   true,
				Pressure: 0.40,
				Observed: 50 * time.Minute,
				Baseline: 10 * time.Minute,
			},
			Signals: []wip.SignalReading{
				{
					Signal:   wip.SignalReviewWait,
					Active:   true,
					Pressure: 0.40,
					Observed: 50 * time.Minute,
					Baseline: 10 * time.Minute,
				},
			},
		},
		Seats: map[string]wip.Scope{
			"claude": {
				Active:         2,
				Target:         3,
				W:              3.0,
				Headroom:       1,
				X:              -1.0,
				Phase:          wip.PhaseOpen,
				Live:           true,
				CountedTaskIDs: []string{"secret-bead-1"},
			},
			"codex": {
				Active:         1,
				Stale:          1,
				Target:         2,
				W:              2.0,
				X:              0.50,
				Phase:          wip.PhaseCongested,
				Live:           true,
				CountedTaskIDs: []string{"secret-bead-2"},
				Bottleneck: wip.SignalReading{
					Signal:   wip.SignalStaleWork,
					Active:   true,
					Pressure: 0.50,
				},
				Signals: []wip.SignalReading{
					{
						Signal:   wip.SignalStaleWork,
						Active:   true,
						Pressure: 0.50,
					},
				},
			},
		},
		IdleSlots: 2,
	}

	snap := board.Snapshot{
		Generation:  1,
		ProjectID:   projectID,
		PublishedAt: now,
		WIP:         &dec,
		Input: board.Input{
			Results: []board.NamedResult{
				{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: now}},
			},
		},
	}

	report, err := buildMetricsReport(snap, board.DefaultConfig(), board.Freshness{Generation: 1, At: now}, now, "24h")
	if err != nil {
		t.Fatalf("buildMetricsReport: %v", err)
	}
	prom := renderPrometheusMetrics(report)

	for _, want := range []string{
		`amq_board_wip_target{project="` + projectID + `",scope="board"} 5`,
		`amq_board_wip_target{project="` + projectID + `",scope="seat",seat="claude"} 3`,
		`amq_board_wip_target{project="` + projectID + `",scope="seat",seat="codex"} 2`,
		`amq_board_wip_pressure{project="` + projectID + `",scope="board",signal="review_wait"} 0.4`,
		`amq_board_wip_pressure{project="` + projectID + `",scope="seat",seat="codex",signal="stale_work"} 0.5`,
		`amq_board_wip_bottleneck{project="` + projectID + `",scope="board",signal="review_wait"} 1`,
		`amq_board_wip_bottleneck{project="` + projectID + `",scope="seat",seat="codex",signal="stale_work"} 1`,
		`amq_board_wip_idle_slots{project="` + projectID + `"} 2`,
		`amq_board_wip_wait_seconds{project="` + projectID + `",signal="review_wait"} 3000`,
		`amq_board_wip_baseline_seconds{project="` + projectID + `",signal="review_wait"} 600`,
	} {
		if !strings.Contains(prom, want) {
			t.Errorf("missing %q in Prometheus output:\n%s", want, prom)
		}
	}
	for _, forbidden := range []string{"secret-bead-1", "secret-bead-2"} {
		if strings.Contains(prom, forbidden) {
			t.Errorf("task ID %q leaked into Prometheus output:\n%s", forbidden, prom)
		}
	}

	rawJSON, err := renderMetrics(report, "json")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"secret-bead-1", "secret-bead-2"} {
		if strings.Contains(string(rawJSON), forbidden) {
			t.Errorf("task ID %q leaked into JSON metrics:\n%s", forbidden, rawJSON)
		}
	}
	if !strings.Contains(string(rawJSON), `"idle_slots": 2`) || !strings.Contains(string(rawJSON), `"profile": "aggressive"`) {
		t.Errorf("JSON metrics missing WIP summary:\n%s", rawJSON)
	}
}

func TestResolveBoardWIPProfile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	queueRoot := filepath.Join(dir, ".agent-mail")
	if err := os.MkdirAll(queueRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	// Missing .amqrc defaults to aggressive with no warning.
	if prof, warn := resolveBoardWIPProfile(queueRoot); prof != wip.ProfileAggressive || warn != "" {
		t.Fatalf("missing .amqrc = (%q, %q), want (aggressive, '')", prof, warn)
	}

	// Valid profile parses cleanly.
	rcPath := filepath.Join(dir, ".amqrc")
	if err := os.WriteFile(rcPath, []byte(`{"root":".agent-mail","dispatch":{"lead":"lead","aggressiveness":"steady"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if prof, warn := resolveBoardWIPProfile(queueRoot); prof != wip.ProfileSteady || warn != "" {
		t.Fatalf("steady .amqrc = (%q, %q), want (steady, '')", prof, warn)
	}

	// Invalid profile warns and falls back to aggressive.
	if err := os.WriteFile(rcPath, []byte(`{"root":".agent-mail","dispatch":{"lead":"lead","aggressiveness":"bogus","pressure_file":"custom/wip-pressure.json"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	prof, pressureFile, warn := resolveBoardWIPConfig(queueRoot)
	if prof != wip.ProfileAggressive || !strings.Contains(warn, "bogus") {
		t.Fatalf("invalid .amqrc = (%q, %q), want (aggressive, warning mentioning bogus)", prof, warn)
	}
	if !strings.HasSuffix(filepath.ToSlash(pressureFile), "/custom/wip-pressure.json") {
		t.Fatalf("pressure_file = %q, want suffix /custom/wip-pressure.json", pressureFile)
	}
}

func TestBoardMetricsExportsPhase3ExternalQuotaAndRework(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 19, 0, 30, 0, time.UTC)
	projectID := "project-" + strings.Repeat("b", 32)

	dec := wip.Decision{
		Version: wip.StateVersion,
		At:      now,
		Profile: wip.ProfileAggressive,
		Alpha:   0.75,
		Board: wip.Scope{
			Active:         2,
			Target:         2,
			W:              2.0,
			X:              0.60,
			Phase:          wip.PhaseCongested,
			Live:           true,
			CountedTaskIDs: []string{"private-task-99"},
			Bottleneck: wip.SignalReading{
				Signal:    wip.SignalExternal,
				SubSignal: "compute_queue",
				Active:    true,
				Pressure:  0.60,
				Util:      0.90,
				Detail:    "external:compute_queue: p=0.90 > alpha=0.75 (queue=4 ratio=2.10)",
			},
			Signals: []wip.SignalReading{
				{
					Signal:    wip.SignalExternal,
					SubSignal: "compute_queue",
					Active:    true,
					Pressure:  0.60,
					Util:      0.90,
				},
			},
		},
		Seats: map[string]wip.Scope{
			"codex": {
				Active: 1, Target: 1, W: 1.0, X: 0.70, Phase: wip.PhaseCongested, Live: true,
				Bottleneck: wip.SignalReading{Signal: wip.SignalQuota, Active: true, Pressure: 0.70},
				Signals: []wip.SignalReading{
					{Signal: wip.SignalQuota, Active: true, Pressure: 0.70},
					{Signal: wip.SignalRework, Active: true, Pressure: 0.35},
				},
			},
		},
	}

	snap := board.Snapshot{
		Generation:  1,
		ProjectID:   projectID,
		PublishedAt: now,
		WIP:         &dec,
		Input: board.Input{
			Results: []board.NamedResult{
				{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: now}},
			},
		},
	}

	report, err := buildMetricsReport(snap, board.DefaultConfig(), board.Freshness{Generation: 1, At: now}, now, "24h")
	if err != nil {
		t.Fatalf("buildMetricsReport: %v", err)
	}
	prom := renderPrometheusMetrics(report)

	for _, want := range []string{
		`amq_board_wip_external_pressure{project="` + projectID + `",signal="compute_queue"} 0.9`,
		`amq_board_wip_pressure{project="` + projectID + `",scope="board",signal="external"} 0.6`,
		`amq_board_wip_bottleneck{project="` + projectID + `",scope="board",signal="external"} 1`,
		`amq_board_wip_pressure{project="` + projectID + `",scope="seat",seat="codex",signal="quota"} 0.7`,
		`amq_board_wip_pressure{project="` + projectID + `",scope="seat",seat="codex",signal="rework"} 0.35`,
		`amq_board_wip_bottleneck{project="` + projectID + `",scope="seat",seat="codex",signal="quota"} 1`,
	} {
		if !strings.Contains(prom, want) {
			t.Errorf("missing %q in Prometheus output:\n%s", want, prom)
		}
	}
	if strings.Contains(prom, "private-task-99") {
		t.Errorf("task ID leaked into Prometheus output:\n%s", prom)
	}
	if got := safeWIPExternalLabel("../unsafe/path"); got != "" {
		t.Fatalf("unsafe external label must be rejected, got %q", got)
	}
}
