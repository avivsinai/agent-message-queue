package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const waitingTestCommit = "80ef0901ad9a7ab0ac288422437bb300270e846f"

func waitingTestRun(active []dispatch.Card, ready pullTestCards) func([]string) ([]byte, error) {
	return func(argv []string) ([]byte, error) {
		if slices.Contains(argv, "--assignee") {
			return json.Marshal(active)
		}
		if index := slices.Index(argv, "--id"); index >= 0 && index+1 < len(argv) {
			for _, card := range active {
				if card.ID == argv[index+1] {
					return json.Marshal([]dispatch.Card{card})
				}
			}
		}
		return ready.run(argv)
	}
}

func waitingAssignment(t *testing.T, root, item string) {
	t.Helper()
	runSendJSONForTest(t, "--root", root, "--me", "lead", "--to", "seat",
		"--kind", format.KindTodo, "--thread", format.DispatchThreadID(item),
		"--context", `{"task_ref":"`+item+`"}`, "--body", "Build "+item, "--json")
}

func waitingReview(t *testing.T, root, item string) string {
	t.Helper()
	result := runSendJSONForTest(t, "--root", root, "--me", "seat", "--to", "other",
		"--kind", format.KindReviewRequest, "--subject", "review "+item,
		"--context", `{"task_ref":"`+item+`","handoff":{"commit":"`+waitingTestCommit+`","reviewer":"other"}}`,
		"--body", "Review the exact head.", "--json")
	return result["id"].(string)
}

func waitingNextError(t *testing.T, root string, run func([]string) ([]byte, error)) error {
	t.Helper()
	_, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, run, syncSharedPR)
	})
	return err
}

func TestDispatchNextHandedOverAndRepairPriority(t *testing.T) {
	t.Run("handover admits next build", func(t *testing.T) {
		root := pullTestQueue(t)
		active := []dispatch.Card{{ID: "work-old", Status: "in_progress", Assignee: "seat"}}
		ready := pullTestCards{{ID: "work-new", Title: "Next", Description: "Build next.", Status: "open", Labels: []string{"fleet"}}}
		run := waitingTestRun(active, ready)
		waitingAssignment(t, root, "work-old")
		review := waitingReview(t, root, "work-old")
		if _, _, err := captureEnvOutput(t, func() error {
			return runReply([]string{"--root", root, "--me", "other", "--id", review,
				"--kind", "status", "--labels", "closed", "--notify", "passive", "--body", "Review is queued; no verdict yet."})
		}); err != nil {
			t.Fatal(err)
		}
		result := dispatchResult(t, root, run, "next", "--me", "seat")
		if result.Item != "work-new" || ready[0].Assignee != "seat" {
			t.Fatalf("next = %+v, ready = %+v", result, ready)
		}
	})
	t.Run("rejection requires repair first", func(t *testing.T) {
		root := pullTestQueue(t)
		active := []dispatch.Card{{ID: "work-old", Status: "in_progress", Assignee: "seat"}}
		ready := pullTestCards{{ID: "work-new", Title: "Next", Description: "Build next.", Status: "open", Labels: []string{"fleet"}}}
		run := waitingTestRun(active, ready)
		waitingAssignment(t, root, "work-old")
		review := waitingReview(t, root, "work-old")
		if _, _, err := captureEnvOutput(t, func() error {
			return runReply([]string{"--root", root, "--me", "other", "--id", review,
				"--verdict", "changes_requested", "--body", "Repair the head."})
		}); err != nil {
			t.Fatal(err)
		}
		err := waitingNextError(t, root, run)
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "repair rejected work before a new build: work-old") || ready[0].Assignee != "" {
			t.Fatalf("next error = %v, ready = %+v", err, ready)
		}
	})
}

func TestDispatchNextRefusesThirdOpenBuild(t *testing.T) {
	root := pullTestQueue(t)
	active := []dispatch.Card{
		{ID: "work-one", Status: "in_progress", Assignee: "seat"},
		{ID: "work-two", Status: "in_progress", Assignee: "seat"},
	}
	ready := pullTestCards{{ID: "work-new", Title: "Third", Description: "Build third.", Status: "open", Labels: []string{"fleet"}}}
	run := waitingTestRun(active, ready)
	for _, item := range []string{"work-one", "work-two"} {
		waitingAssignment(t, root, item)
		waitingReview(t, root, item)
	}
	err := waitingNextError(t, root, run)
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "2 open builds") ||
		!strings.Contains(err.Error(), "one must merge or be parked first") || ready[0].Assignee != "" {
		t.Fatalf("next error = %v, ready = %+v", err, ready)
	}
}

func TestDispatchParkResumeAuthorizationAndAdmission(t *testing.T) {
	root := pullTestQueue(t)
	active := []dispatch.Card{{ID: "work-old", Status: "in_progress", Assignee: "seat"}}
	ready := pullTestCards{{ID: "work-new", Title: "Next", Description: "Build next.", Status: "open", Labels: []string{"fleet"}}}
	run := waitingTestRun(active, ready)
	waitingAssignment(t, root, "work-old")
	_, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"park", "work-old", "--root", root, "--me", "other", "--reason", "outside decision", "--tracker", "beads"}, run, syncSharedPR)
	})
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "only holder seat or requester lead") {
		t.Fatalf("unauthorized park = %v", err)
	}
	parked := dispatchResult(t, root, run, "park", "work-old", "--me", "seat", "--reason", "outside decision", "--tracker", "beads")
	if !parked.Parked || parked.ParkEvent == "" {
		t.Fatalf("park = %+v", parked)
	}
	replayedPark := dispatchResult(t, root, run, "park", "work-old", "--me", "seat", "--reason", "outside decision", "--tracker", "beads")
	if replayedPark.ParkEvent != parked.ParkEvent {
		t.Fatalf("park retry = %+v, first = %+v", replayedPark, parked)
	}
	waitingReview(t, root, "work-old")
	result := dispatchResult(t, root, run, "next", "--me", "seat")
	if result.Item != "work-new" {
		t.Fatalf("next while parked = %+v", result)
	}
	resumed := dispatchResult(t, root, run, "park", "work-old", "--me", "lead", "--resume", "--tracker", "beads")
	if resumed.Parked || resumed.ParkEvent == "" || resumed.ParkEvent == parked.ParkEvent {
		t.Fatalf("resume = %+v, park = %+v", resumed, parked)
	}
	replayedResume := dispatchResult(t, root, run, "park", "work-old", "--me", "lead", "--resume", "--tracker", "beads")
	if replayedResume.ParkEvent != resumed.ParkEvent {
		t.Fatalf("resume retry = %+v, first = %+v", replayedResume, resumed)
	}
	err = waitingNextError(t, root, run)
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "seat already holds work-new") {
		t.Fatalf("next after resume = %v", err)
	}
	scan, readErr := thread.CollectAll([]thread.ScanRoot{threadOpenScanRoot(root)}, time.Time{}, nil, nil)
	if readErr != nil {
		t.Fatal(readErr)
	}
	var starts, ends int
	for _, message := range scan.Entries {
		if message.Thread != format.DispatchThreadID("work-old") || message.Context["event"] != format.DispatchParkEvent {
			continue
		}
		if message.Context["reason"] != "outside decision" || message.Context["started_at"] == "" {
			t.Fatalf("incomplete park event: %+v", message.Context)
		}
		if message.Context["ended_at"] == "" {
			starts++
		} else {
			ends++
		}
	}
	if starts != 1 || ends != 1 {
		t.Fatalf("park events: starts=%d ends=%d", starts, ends)
	}
}

func TestDispatchParkReasonValidation(t *testing.T) {
	root := pullTestQueue(t)
	run := waitingTestRun(nil, nil)
	_, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"park", "work-old", "--root", root, "--me", "seat", "--reason", "   ", "--tracker", "beads"}, run, syncSharedPR)
	})
	if GetExitCode(err) != ExitUsage {
		t.Fatalf("empty park reason = %v", err)
	}
	_, _, err = captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"park", "work-old", "--root", root, "--me", "seat", "--resume", "--reason", "new", "--tracker", "beads"}, run, syncSharedPR)
	})
	if GetExitCode(err) != ExitUsage {
		t.Fatalf("resume reason = %v", err)
	}
}
