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
	if err := os.WriteFile(rcPath, []byte(`{"root":".agent-mail","dispatch":{"lead":"lead","aggressiveness":"bogus"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if prof, warn := resolveBoardWIPProfile(queueRoot); prof != wip.ProfileAggressive || !strings.Contains(warn, "bogus") {
		t.Fatalf("invalid .amqrc = (%q, %q), want (aggressive, warning mentioning bogus)", prof, warn)
	}
}
