package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/wip"
)

func TestDispatchCLIWIPRefusalForceOverrideAndInvalidAggressivenessWarning(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "seat", "peer")
	// Invalid dispatch.aggressiveness must warn on stderr and NOT break messaging/dispatch.
	if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","aggressiveness":"warp"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Write a fresh congested wip-state.json holding seat.
	now := time.Now().UTC()
	raw, err := wip.MarshalCheckpoint(wip.Checkpoint{
		Version: wip.StateVersion,
		State:   wip.NewState(),
		Decision: wip.Decision{
			Version: wip.StateVersion,
			At:      now,
			Profile: wip.ProfileAggressive,
			Alpha:   0.75,
			Board: wip.Scope{
				Active:         5,
				Target:         4,
				X:              0.40,
				Phase:          wip.PhaseCongested,
				CountedTaskIDs: []string{"work-1", "work-2"},
				Bottleneck: wip.SignalReading{
					Signal:   wip.SignalReviewWait,
					Active:   true,
					Pressure: 0.40,
					Observed: 40 * time.Minute,
					Baseline: 8 * time.Minute,
					Detail:   "review_wait: median 40m vs baseline 8m (u=0.80 > alpha=0.75, persisted 10m)",
				},
			},
			Seats: map[string]wip.Scope{
				"seat": {Active: 1, Target: 3, Headroom: 2, X: -1, Live: true},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	boardDir := filepath.Join(root, "extensions", "board")
	if err := os.MkdirAll(boardDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(boardDir, "wip-state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Ordinary assign is refused with hand-verifiable numbers + stderr warning for bad aggressiveness.
	_, stderr, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"assign", "work-9", "--root", root, "--me", "lead", "--to", "seat", "--tracker", "none", "--body", "Build feature"}, nil, syncSharedPR)
	})
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("expected ActionRequired refusal, got err=%v", err)
	}
	if !strings.Contains(stderr, "warp") || !strings.Contains(stderr, "defaulting to aggressive") {
		t.Errorf("expected invalid aggressiveness warning on stderr, got %q", stderr)
	}
	for _, want := range []string{"active=5", "target=4", "wait=40m", "baseline=8m", "pressure=0.40", "work-1, work-2", `--force-wip "<reason>"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal missing %q:\n%s", want, err.Error())
		}
	}

	// 2. Empty --force-wip is a usage error.
	_, _, err = captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"assign", "work-9", "--root", root, "--me", "lead", "--to", "seat", "--tracker", "none", "--body", "Build feature", "--force-wip", "   "}, nil, syncSharedPR)
	})
	if GetExitCode(err) != ExitUsage {
		t.Fatalf("expected UsageError for blank --force-wip, got %v", err)
	}

	// 3. Valid --force-wip admits and records reason in the emitted message context.
	stdout, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"assign", "work-9", "--root", root, "--me", "lead", "--to", "seat", "--tracker", "none", "--body", "Urgent fix", "--force-wip", "urgent release blocker"}, nil, syncSharedPR)
	})
	if err != nil || !strings.Contains(stdout, "work-9: assigned to seat") {
		t.Fatalf("forced assign failed: stdout=%q err=%v", stdout, err)
	}
	entries, err := os.ReadDir(fsq.AgentInboxNew(root, "seat"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 delivered message, entries=%v err=%v", entries, err)
	}
	msg, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "seat"), entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if got := msg.Header.Context[boardcontract.DispatchForceWIPReason]; got != "urgent release blocker" {
		t.Fatalf("message context force_wip_reason = %v, want urgent release blocker", got)
	}
}
