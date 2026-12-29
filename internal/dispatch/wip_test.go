package dispatch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/wip"
)

func setupWIPQueue(t *testing.T) (*fsq.DeliveryRoot, thread.ScanRoot, string) {
	t.Helper()
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"seat", "lead", "peer"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fs.Close() })
	return fs, thread.ScanRoot{Root: filepath.Clean(root)}, root
}

func writeTestWIPCheckpoint(t *testing.T, root string, dec wip.Decision) {
	t.Helper()
	raw, err := wip.MarshalCheckpoint(wip.Checkpoint{
		Version:  wip.StateVersion,
		State:    wip.NewState(),
		Decision: dec,
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "extensions", "board")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "wip-state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchAssignWIPColdStartRefusalAndForceOverride(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	t.Run("missing_wip_state_cold_start_admits", func(t *testing.T) {
		t.Parallel()
		fs, scanRoot, _ := setupWIPQueue(t)
		var sent []Message
		res, err := Run(Request{
			Action: "assign", Item: "work-1", Actor: "lead", To: "seat",
			Body: "Implement feature.", Root: scanRoot, Now: now,
		}, fs, Services{
			Send: func(_ string, m Message) (string, error) {
				sent = append(sent, m)
				return "msg-1", nil
			},
		})
		if err != nil || res.Opener != "msg-1" || len(sent) != 1 {
			t.Fatalf("cold-start assign failed: res=%+v err=%v", res, err)
		}
	})

	t.Run("stale_wip_state_cold_start_admits", func(t *testing.T) {
		t.Parallel()
		fs, scanRoot, root := setupWIPQueue(t)
		// Decision is 1 hour old (> DefaultWIPMaxAge=15m) -> must fail open.
		writeTestWIPCheckpoint(t, root, wip.Decision{
			Version: wip.StateVersion,
			At:      now.Add(-time.Hour),
			Profile: wip.ProfileAggressive,
			Alpha:   0.75,
			Board:   wip.Scope{Active: 5, Target: 5, X: 0.90, Phase: wip.PhaseCongested},
		})
		res, err := Run(Request{
			Action: "assign", Item: "work-2", Actor: "lead", To: "seat",
			Body: "Implement feature.", Root: scanRoot, Now: now,
		}, fs, Services{
			Send: func(_ string, _ Message) (string, error) { return "msg-2", nil },
		})
		if err != nil || res.Opener != "msg-2" {
			t.Fatalf("stale-decision assign should cold-start admit: res=%+v err=%v", res, err)
		}
	})

	t.Run("congested_board_refuses_with_hand_verifiable_numbers_and_force_wip_overrides", func(t *testing.T) {
		t.Parallel()
		fs, scanRoot, root := setupWIPQueue(t)
		writeTestWIPCheckpoint(t, root, wip.Decision{
			Version: wip.StateVersion,
			At:      now.Add(-time.Minute),
			Profile: wip.ProfileAggressive,
			Alpha:   0.75,
			Board: wip.Scope{
				Active:         6,
				Target:         5,
				X:              0.32,
				Phase:          wip.PhaseCongested,
				CountedTaskIDs: []string{"work-a", "work-b"},
				OldestWaitID:   "PR-42",
				OldestWaitAge:  50 * time.Minute,
				OldestWaitKind: wip.WaitReview,
				Bottleneck: wip.SignalReading{
					Signal:   wip.SignalReviewWait,
					Active:   true,
					Pressure: 0.32,
					Observed: 45 * time.Minute,
					Baseline: 9 * time.Minute,
					Detail:   "review_wait: median 45m vs baseline 9m (u=0.80 > alpha=0.75, persisted 10m)",
				},
			},
			Seats: map[string]wip.Scope{
				"seat": {Active: 1, Target: 3, Headroom: 2, X: -1, Live: true},
			},
		})

		// Ordinary assign is refused with hand-verifiable numbers.
		_, err := Run(Request{
			Action: "assign", Item: "work-3", Actor: "lead", To: "seat",
			Body: "Implement feature.", Root: scanRoot, Now: now,
		}, fs, Services{
			Send: func(_ string, _ Message) (string, error) { return "", fmt.Errorf("should not send") },
		})
		if exitcode.GetExitCode(err) != exitcode.ExitActionRequired {
			t.Fatalf("expected ActionRequired refusal, got %v", err)
		}
		for _, want := range []string{
			"active=6", "target=5", "review_wait", "wait=45m", "baseline=9m",
			"pressure=0.32", "work-a, work-b", `--force-wip "<reason>"`,
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal missing %q:\n%s", want, err.Error())
			}
		}

		// Explicit --force-wip override admits and audits the reason in message Context.
		var sent Message
		res, err := Run(Request{
			Action: "assign", Item: "work-3", Actor: "lead", To: "seat",
			Body: "Implement hotfix.", ForceWIP: "owner-authorized prod hotfix",
			Root: scanRoot, Now: now,
		}, fs, Services{
			Send: func(_ string, m Message) (string, error) {
				sent = m
				return "msg-forced", nil
			},
		})
		if err != nil || res.Opener != "msg-forced" {
			t.Fatalf("forced override failed: res=%+v err=%v", res, err)
		}
		if got := sent.Context[boardcontract.DispatchForceWIPReason]; got != "owner-authorized prod hotfix" {
			t.Fatalf("force_wip_reason context = %v, want owner-authorized prod hotfix", got)
		}
	})
}

func TestDispatchNextDrainFirstAndParallelHeadroom(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	t.Run("parallel_claim_admitted_up_to_learned_headroom", func(t *testing.T) {
		t.Parallel()
		fs, scanRoot, root := setupWIPQueue(t)
		writeTestWIPCheckpoint(t, root, wip.Decision{
			Version: wip.StateVersion,
			At:      now.Add(-time.Minute),
			Profile: wip.ProfileAggressive,
			Alpha:   0.75,
			Board:   wip.Scope{Active: 1, Target: 5, Headroom: 4, X: -1, Live: true, CountedTaskIDs: []string{"work-active"}},
			Seats: map[string]wip.Scope{
				"seat": {Active: 1, Target: 3, Headroom: 2, X: -1, Live: true, CountedTaskIDs: []string{"work-active"}},
			},
		})

		ready := Card{ID: "work-second", Title: "Second parallel task", Description: "Build it.", Status: "open", Labels: []string{"fleet"}}
		activeCard := Card{ID: "work-active", Title: "First task", Status: "in_progress", Assignee: "seat", IssueType: "task"}
		beads := Beads{
			Required: true,
			Run: func(argv []string) ([]byte, error) {
				switch {
				case slices.Contains(argv, "where"):
					return []byte(`{"path":".beads"}`), nil
				case slices.Contains(argv, "--assignee"):
					return json.Marshal([]Card{activeCard})
				case slices.Contains(argv, "ready"):
					return json.Marshal([]Card{ready})
				case slices.Contains(argv, "--id"):
					return json.Marshal([]Card{ready})
				case slices.Contains(argv, "--claim"):
					ready.Assignee = "seat"
					ready.Status = "in_progress"
					return json.Marshal([]Card{ready})
				default:
					return nil, fmt.Errorf("unexpected bd command %v", argv)
				}
			},
		}
		seq := 0
		res, err := Next(Request{
			Action: "next", Actor: "seat", To: "seat", PullLead: "lead", Root: scanRoot, Now: now,
		}, fs, beads, func(string, Message) (string, error) {
			seq++
			return fmt.Sprintf("msg-%d", seq), nil
		})
		if err != nil || res.Item != "work-second" {
			t.Fatalf("expected parallel claim of work-second under headroom, got res=%+v err=%v", res, err)
		}
	})

	t.Run("owed_review_drain_blocks_ahead_of_parallel_headroom", func(t *testing.T) {
		t.Parallel()
		fs, scanRoot, root := setupWIPQueue(t)
		writeTestWIPCheckpoint(t, root, wip.Decision{
			Version: wip.StateVersion,
			At:      now.Add(-time.Minute),
			Profile: wip.ProfileAggressive,
			Alpha:   0.75,
			Board:   wip.Scope{Active: 1, Target: 5, Headroom: 4, X: -1, Live: true},
			Seats: map[string]wip.Scope{
				"seat": {Active: 1, Target: 3, Headroom: 2, X: -1, Live: true},
			},
		})
		// Write an open review_request addressed to seat.
		revMsg := format.Message{
			Header: format.Header{
				Schema: 1, ID: "rev-001", From: "lead", To: []string{"seat"},
				Thread: "pr/123", Subject: "Review PR #123", Kind: format.KindReviewRequest,
				Created: time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339),
			},
			Body: "Please review PR #123.",
		}
		raw, err := revMsg.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "seat"), "rev-001.md"), raw, 0o600); err != nil {
			t.Fatal(err)
		}

		beads := Beads{
			Required: true,
			Run: func(argv []string) ([]byte, error) {
				if slices.Contains(argv, "--assignee") {
					return []byte("[]"), nil
				}
				return nil, fmt.Errorf("should not reach ready/claim when review is owed: %v", argv)
			},
		}
		_, err = Next(Request{
			Action: "next", Actor: "seat", To: "seat", PullLead: "lead", Root: scanRoot, Now: now,
		}, fs, beads, func(string, Message) (string, error) {
			return "", fmt.Errorf("should not send")
		})
		if exitcode.GetExitCode(err) != exitcode.ExitActionRequired || !strings.Contains(err.Error(), "rev-001") {
			t.Fatalf("expected drain-first review refusal naming rev-001, got %v", err)
		}
	})
}

func TestDispatchWIPPhase3SignalsAndFailOpen(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 19, 0, 30, 0, time.UTC)

	t.Run("quota_exhausted_seat_refuses_and_suggests_healthy_peer", func(t *testing.T) {
		t.Parallel()
		fs, scanRoot, root := setupWIPQueue(t)
		writeTestWIPCheckpoint(t, root, wip.Decision{
			Version: wip.StateVersion,
			At:      now.Add(-time.Minute),
			Profile: wip.ProfileAggressive,
			Alpha:   0.75,
			Board:   wip.Scope{Active: 1, Target: 6, Headroom: 5, X: -1, Live: true},
			Seats: map[string]wip.Scope{
				"seat": {
					Active: 0, Target: 2, Headroom: 0, X: 1.0, Live: true, QuotaExhausted: true,
					Bottleneck: wip.SignalReading{
						Signal: wip.SignalQuota, Active: true, Pressure: 1.0,
						Detail: "quota: 5h exhausted (used 100/100, resets in 1h)",
					},
				},
				"peer": {Active: 1, Target: 3, Headroom: 2, X: -1, Live: true},
			},
		})
		_, err := Run(Request{
			Action: "assign", Item: "work-q1", Actor: "lead", To: "seat",
			Body: "Build feature.", Root: scanRoot, Now: now,
		}, fs, Services{
			Send: func(_ string, _ Message) (string, error) { return "", fmt.Errorf("should not send") },
		})
		if exitcode.GetExitCode(err) != exitcode.ExitActionRequired {
			t.Fatalf("expected ActionRequired refusal, got %v", err)
		}
		for _, want := range []string{"bottleneck=quota:", "5h exhausted", "seat with most headroom: peer (2 open)"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("quota refusal missing %q:\n%s", want, err.Error())
			}
		}
	})

	t.Run("rework_congested_seat_refuses_with_wilson_numbers", func(t *testing.T) {
		t.Parallel()
		fs, scanRoot, root := setupWIPQueue(t)
		writeTestWIPCheckpoint(t, root, wip.Decision{
			Version: wip.StateVersion,
			At:      now.Add(-time.Minute),
			Profile: wip.ProfileAggressive,
			Alpha:   0.75,
			Board:   wip.Scope{Active: 2, Target: 6, Headroom: 4, X: -1, Live: true},
			Seats: map[string]wip.Scope{
				"seat": {
					Active: 1, Target: 1, Headroom: 0, X: 0.48, Live: true,
					CountedTaskIDs: []string{"work-rw0"},
					Bottleneck: wip.SignalReading{
						Signal: wip.SignalRework, Active: true, Pressure: 0.48,
						Detail: "rework: 4/5 bounced (wilson80=0.61 vs fleet 0.25)",
					},
				},
			},
		})
		_, err := Run(Request{
			Action: "assign", Item: "work-rw1", Actor: "lead", To: "seat",
			Body: "Build feature.", Root: scanRoot, Now: now,
		}, fs, Services{
			Send: func(_ string, _ Message) (string, error) { return "", fmt.Errorf("should not send") },
		})
		if exitcode.GetExitCode(err) != exitcode.ExitActionRequired {
			t.Fatalf("expected ActionRequired refusal, got %v", err)
		}
		for _, want := range []string{"bottleneck=rework:", "wilson80=0.61", "pressure=0.48", "work-rw0"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("rework refusal missing %q:\n%s", want, err.Error())
			}
		}
	})

	t.Run("live_external_pressure_overlays_and_refuses_with_signal_name", func(t *testing.T) {
		t.Parallel()
		fs, scanRoot, root := setupWIPQueue(t)
		// Board decision published 45s ago had 1 slot left (active=3, target=4).
		writeTestWIPCheckpoint(t, root, wip.Decision{
			Version: wip.StateVersion,
			At:      now.Add(-45 * time.Second),
			Profile: wip.ProfileAggressive,
			Alpha:   0.75,
			Board:   wip.Scope{Active: 3, Target: 4, Headroom: 1, X: -1, Live: true, CountedTaskIDs: []string{"work-e1", "work-e2", "work-e3"}},
			Seats: map[string]wip.Scope{
				"seat": {Active: 1, Target: 3, Headroom: 2, X: -1, Live: true},
			},
		})
		// Newer wip-pressure.json spikes compute_queue to 0.96 -> cuts board target 4 -> 3 -> holds!
		extPath := filepath.Join(root, "extensions", "board", "wip-pressure.json")
		if err := os.WriteFile(extPath, []byte(`{
			"version": 1,
			"updated_at": "2026-12-29T19:00:00Z",
			"ttl_s": 60,
			"signals": [
				{"name": "compute_queue", "pressure": 0.96, "detail": "queue=5 ratio=2.30"}
			]
		}`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Run(Request{
			Action: "assign", Item: "work-e4", Actor: "lead", To: "seat",
			Body: "Build feature.", Root: scanRoot, Now: now,
		}, fs, Services{
			Send: func(_ string, _ Message) (string, error) { return "", fmt.Errorf("should not send") },
		})
		if exitcode.GetExitCode(err) != exitcode.ExitActionRequired {
			t.Fatalf("expected external pressure refusal, got %v", err)
		}
		for _, want := range []string{"active=3", "target=3", "bottleneck=external:compute_queue", "queue=5 ratio=2.30"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("external refusal missing %q:\n%s", want, err.Error())
			}
		}
	})

	t.Run("corrupt_expired_and_unsupported_external_pressure_fail_open", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			body string
		}{
			{"corrupt_json", `{broken`},
			{"expired_ttl", `{"version":1,"updated_at":"2026-12-29T18:50:00Z","ttl_s":60,"signals":[{"name":"compute_queue","pressure":0.99}]}`},
			{"bad_version", `{"version":9,"updated_at":"2026-12-29T19:00:00Z","ttl_s":60,"signals":[{"name":"compute_queue","pressure":0.99}]}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				fs, scanRoot, root := setupWIPQueue(t)
				writeTestWIPCheckpoint(t, root, wip.Decision{
					Version: wip.StateVersion,
					At:      now.Add(-45 * time.Second),
					Profile: wip.ProfileAggressive,
					Alpha:   0.75,
					Board:   wip.Scope{Active: 3, Target: 4, Headroom: 1, X: -1, Live: true},
					Seats:   map[string]wip.Scope{"seat": {Active: 1, Target: 3, Headroom: 2, X: -1, Live: true}},
				})
				customPath := filepath.Join(t.TempDir(), "wip-pressure.json")
				if err := os.WriteFile(customPath, []byte(tc.body), 0o600); err != nil {
					t.Fatal(err)
				}
				res, err := Run(Request{
					Action: "assign", Item: "work-ok", Actor: "lead", To: "seat",
					Body: "Build feature.", Root: scanRoot, WIPPressureFile: customPath, Now: now,
				}, fs, Services{
					Send: func(_ string, _ Message) (string, error) { return "msg-ok", nil },
				})
				if err != nil || res.Opener != "msg-ok" {
					t.Fatalf("%s must fail open and admit, got res=%+v err=%v", tc.name, res, err)
				}
			})
		}
	})
}
