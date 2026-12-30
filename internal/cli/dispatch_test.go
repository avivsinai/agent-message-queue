package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func dispatchResult(t *testing.T, root string, run func([]string) ([]byte, error), args ...string) dispatch.Result {
	t.Helper()
	args = append(args, "--root", root, "--json")
	out, stderr, err := captureEnvOutput(t, func() error { return dispatchWithTools(args, run, syncSharedPR) })
	if err != nil {
		t.Fatalf("dispatch %s: %v (%s; %s)", args[0], err, out, stderr)
	}
	var result dispatch.Result
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("dispatch result %q: %v", out, err)
	}
	return result
}

func TestDispatchSizeWarningSkipsNonBeadsTracker(t *testing.T) {
	stdout, stderr, err := captureEnvOutput(t, func() error {
		return writeDispatchSizeWarning("assign", nil, dispatch.Result{Item: "work-123", Tracker: "none"})
	})
	if err != nil || stdout != "" || stderr != "" {
		t.Fatalf("non-Beads size warning: stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
}

func TestDispatchMedianToolBoundsRead(t *testing.T) {
	if os.Getenv("AMQ_TEST_DISPATCH_MEDIAN_TIMEOUT") == "1" {
		time.Sleep(5 * time.Second)
		return
	}
	t.Setenv("AMQ_TEST_DISPATCH_MEDIAN_TIMEOUT", "1")
	_, err := dispatchMedianTool([]string{os.Args[0], "-test.run=^TestDispatchMedianToolBoundsRead$"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("median read error = %v, want context deadline exceeded", err)
	}
	estimate := 400
	stdout, stderr, warningErr := captureEnvOutput(t, func() error {
		return writeDispatchSizeWarning("assign", func([]string) ([]byte, error) { return nil, err }, dispatch.Result{
			Item: "work-123", Tracker: "beads", EstimatedMinutes: &estimate,
		})
	})
	if warningErr != nil || stdout != "" || stderr != "" {
		t.Fatalf("timed-out median warning: stdout=%q stderr=%q err=%v", stdout, stderr, warningErr)
	}
}

func TestDispatchAssignStandaloneBrief(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "seat")
	t.Setenv("PATH", t.TempDir())
	args := []string{"assign", "équipe/提案", "--me", "lead", "--to", "seat", "--body", "Build the parser."}
	first := dispatchResult(t, root, dispatchTool, args...)
	second := dispatchResult(t, root, dispatchTool, args...)
	files, err := os.ReadDir(fsq.AgentInboxNew(root, "seat"))
	if err != nil || len(files) != 1 {
		t.Fatalf("recipient inbox = %v, %v", files, err)
	}
	m, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "seat"), files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if first.Tracker != "none" || first.Opener != m.Header.ID || second.Opener != first.Opener || m.Header.Context[format.TaskRefKey] != args[1] || strings.TrimSuffix(m.Body, "\n") != "Build the parser.\n\nBead: équipe/提案" || !strings.HasPrefix(m.Header.Thread, "work/") {
		t.Fatalf("assignment %+v, retry %+v, message %+v", first, second, m)
	}
}

func TestDispatchAssignHydratesUpdatesCardAndWarnsMissingEstimate(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "seat")
	var updates [][]string
	run := func(argv []string) ([]byte, error) {
		switch {
		case slices.Contains(argv, "where"):
			return []byte(`{"path":"/project/.beads"}`), nil
		case slices.Contains(argv, "list"):
			return []byte(`[{"id":"work-123","title":"Parser","description":"Implement the parser.","status":"open","priority":2}]`), nil
		case argv[1] == "update":
			updates = append(updates, argv)
			return nil, nil
		default:
			return nil, fmt.Errorf("unexpected command %v", argv)
		}
	}
	stdout, stderr, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"assign", "work-123", "--me", "lead", "--to", "seat", "--tracker", "beads", "--root", root, "--json"}, run, syncSharedPR)
	})
	if err != nil {
		t.Fatalf("assign with missing estimate: %v (%s; %s)", err, stdout, stderr)
	}
	var res dispatch.Result
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("assignment result %q: %v", stdout, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &fields); err != nil {
		t.Fatal(err)
	}
	if raw, ok := fields["estimated_minutes"]; !ok || string(raw) != "null" {
		t.Fatalf("missing estimate must be explicit JSON null: %s", stdout)
	}
	m, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "seat"), res.Opener+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Tracker != "beads" || res.Priority == nil || *res.Priority != 2 || res.EstimatedMinutes != nil || !strings.Contains(stderr, "warning: work-123 has no estimate; run bd update work-123 --estimate <minutes>.") || strings.Count(stderr, "warning:") != 1 || m.Header.Subject != "Parser" || strings.TrimSuffix(m.Body, "\n") != "Implement the parser.\n\nBead: work-123" || len(updates) != 1 || !slices.Equal(updates[0], []string{"bd", "update", "work-123", "--assignee", "seat", "--status", "in_progress", "--if-status", "open", "--if-assignee", ""}) {
		t.Fatalf("card assignment %+v, message %+v, updates %v, warnings %q", res, m, updates, stderr)
	}
}

// Regression: agent-message-queue-lipf — two queues read one card before
// either wrote; the losing tracker write must not overwrite the winner.
func TestDispatchAssignRefusesStaleCardGeneration(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "seat")
	cmd := exec.Command("sh", "-c", "exit 13")
	runErr := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(runErr, &exit) || exit.ExitCode() != 13 {
		t.Skipf("shell exit helper unavailable: %v", runErr)
	}
	run := func(argv []string) ([]byte, error) {
		switch {
		case slices.Contains(argv, "where"):
			return []byte(`{"path":"/project/.beads"}`), nil
		case slices.Contains(argv, "list"):
			return []byte(`[{"id":"work-race","status":"open"}]`), nil
		case argv[1] == "update":
			return nil, runErr
		default:
			return nil, fmt.Errorf("unexpected command %v", argv)
		}
	}
	out, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"assign", "work-race", "--me", "lead", "--to", "seat", "--body", "Ship.", "--tracker", "beads", "--root", root, "--json"}, run, syncSharedPR)
	})
	var result dispatch.Result
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &result) != nil || result.FailedLeg != "tracker" || result.TrackerError == "" {
		t.Fatalf("stale assignment output=%q err=%v result=%+v", out, err, result)
	}
}

func TestDispatchMoveTransfersHeldCard(t *testing.T) {
	for _, holder := range []string{"predecessor", "third seat", "unheld", "self"} {
		t.Run(holder, func(t *testing.T) {
			root := initializedSendMailboxRoot(t, "lead", "first", "second", "third")
			assignee, status := "", "open"
			var updates [][]string
			run := func(argv []string) ([]byte, error) {
				switch {
				case slices.Contains(argv, "where"):
					return []byte(`{"path":"/project/.beads"}`), nil
				case slices.Contains(argv, "list"):
					return []byte(fmt.Sprintf(`[{"id":"work-6enc","status":%q,"assignee":%q}]`, status, assignee)), nil
				case argv[1] == "update":
					updates = append(updates, argv)
					// The holder precondition authorizes transfer and enforces CAS.
					if holder == "predecessor" && assignee == "first" && !slices.Contains(argv, "--if-assignee") {
						return nil, fmt.Errorf("cannot reassign work-6enc without holder precondition")
					}
					for i, arg := range argv {
						if arg == "--assignee" {
							assignee, status = argv[i+1], "in_progress"
						}
					}
					return nil, nil
				default:
					return nil, fmt.Errorf("unexpected command %v", argv)
				}
			}
			assigned := dispatchResult(t, root, run, "assign", "work-6enc", "--me", "lead", "--to", "first", "--body", "Ship.", "--tracker", "beads")
			if holder == "unheld" {
				assignee = ""
			}
			if holder == "third seat" {
				// The report names a foreign holder, not the predecessor. The
				// read-compare must refuse before committing bus transfer legs.
				assignee = "third"
			}
			target := "second"
			if holder == "self" {
				target = "lead"
			}
			args := []string{"move", "work-6enc", "--me", "lead", "--to", target, "--reason", "rebalance", "--tracker", "beads", "--root", root, "--json"}
			out, _, err := captureEnvOutput(t, func() error { return dispatchWithTools(args, run, syncSharedPR) })
			if holder == "third seat" {
				var result dispatch.Result
				entries, _ := os.ReadDir(fsq.AgentInboxNew(root, "second"))
				if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "held by third") || len(updates) != 1 || json.Unmarshal([]byte(out), &result) != nil || result.BusCommitted || len(entries) != 0 {
					t.Fatalf("third holder: output=%q err=%v updates=%v destination=%d", out, err, updates, len(entries))
				}
				return
			}
			if holder == "self" {
				firstEntries, _ := os.ReadDir(fsq.AgentInboxNew(root, "first"))
				leadEntries, _ := os.ReadDir(fsq.AgentInboxNew(root, "lead"))
				original, readErr := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "first"), assigned.Opener+".md"))
				want := "a seat cannot assign an item to itself, because an assignee cannot finish its own item; another seat must be the requester; user runs the move, or the requester runs amq dispatch finish work-6enc --disposition withdrawn --reason ... and another seat runs amq dispatch assign work-6enc --to <seat> --reopen"
				if GetExitCode(err) != ExitUsage || out != "" || err.Error() != want || readErr != nil || original.Header.Thread != assigned.Thread || len(updates) != 1 || assignee != "first" || status != "in_progress" || len(firstEntries) != 1 || len(leadEntries) != 0 {
					t.Fatalf("self move: output=%q err=%v updates=%v card=%s/%s first=%d lead=%d read=%v", out, err, updates, assignee, status, len(firstEntries), len(leadEntries), readErr)
				}
				return
			}
			if err != nil || len(updates) != 2 || slices.Contains(updates[1], "--force") || slices.Contains(updates[0], "--force") || assignee != target || !slices.Contains(updates[1], "--if-status") || !slices.Contains(updates[1], "--if-assignee") || updates[1][len(updates[1])-1] != map[string]string{"predecessor": "first", "unheld": ""}[holder] {
				t.Fatalf("%s holder: output=%q err=%v updates=%v assignee=%q", holder, out, err, updates, assignee)
			}
			entries, readErr := os.ReadDir(fsq.AgentInboxNew(root, target))
			if readErr != nil || len(entries) != 1 {
				t.Fatalf("%s destination: entries=%v err=%v", holder, entries, readErr)
			}
			moved, readErr := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, target), entries[0].Name()))
			if readErr != nil || strings.Count(moved.Body, "Bead: work-6enc") != 1 {
				t.Fatalf("%s moved body = %q, err = %v", holder, moved.Body, readErr)
			}
			dispatchResult(t, root, run, args...)
			if len(updates) != 2 {
				t.Fatalf("%s replay: calls=%v", holder, updates)
			}
		})
	}
}

func TestDispatchMoveResumesDeliveredAssignment(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "first", "second")
	a := dispatchResult(t, root, dispatchTool, "assign", "item", "--body", "Ship the parser.", "--me", "lead", "--to", "first", "--tracker", "none")
	// The process stopped after delivering B. Only the recipient's copy remains.
	b := runSendJSONForTest(t, "--root", root, "--me", "lead", "--to", "second", "--thread", a.Thread, "--kind", "todo", "--subject", "item", "--body", "Ship the parser.", "--context", `{"task_ref":"item"}`, "--json")["id"].(string)
	if err := os.Remove(filepath.Join(fsq.AgentOutboxSent(root, "lead"), b+".md")); err != nil {
		t.Fatal(err)
	}
	args := []string{"move", "item", "--me", "lead", "--to", "second", "--reason", "new owner", "--tracker", "none"}
	moved := dispatchResult(t, root, dispatchTool, args...)
	again := dispatchResult(t, root, dispatchTool, args...)
	if moved.Opener != b || again.Opener != b || again.Settlement != moved.Settlement || again.Notice != moved.Notice {
		t.Fatalf("move %+v, retry %+v", moved, again)
	}
	dst, err := os.ReadDir(fsq.AgentInboxNew(root, "second"))
	if err != nil || len(dst) != 1 {
		t.Fatalf("destination %v: %v", dst, err)
	}
	src, err := os.ReadDir(fsq.AgentInboxNew(root, "first"))
	if err != nil || len(src) != 3 {
		t.Fatalf("original seat %v: %v", src, err)
	}
	settle, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "first"), moved.Settlement+".md"))
	if err != nil {
		t.Fatal(err)
	}
	stop, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "first"), moved.Notice+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if settle.Header.Context["superseded_by"] != b || settle.Header.Context["settlement_reason"] != "new owner" || settle.Header.Notify != format.NotifyPassive || stop.Header.Notify != format.NotifyWake || !slices.Equal(stop.Header.Refs, []string{a.Opener}) || !slices.Contains(stop.Header.Labels, "moved") {
		t.Fatalf("settle %+v, stop %+v", settle, stop)
	}
}

// agent-message-queue-iaof: the owner (user) must be able to move a
// lead-assigned work item, keep successor lineage for idempotent retry, and
// still refuse non-owner, non-requester actors.
func TestDispatchOwnerMovesLeadAssignedItemAndRetriesIdempotently(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "user", "first", "second", "other")
	assignee := ""
	status := "open"
	var assignCalls [][]string
	run := func(argv []string) ([]byte, error) {
		switch {
		case slices.Contains(argv, "where"):
			return []byte(`{"path":"/project/.beads"}`), nil
		case slices.Contains(argv, "list"):
			return []byte(fmt.Sprintf(`[{"id":"work-iaof","title":"Owner move","description":"Ship owner move.","status":%q,"assignee":%q}]`, status, assignee)), nil
		case argv[1] == "update":
			assignCalls = append(assignCalls, slices.Clone(argv))
			for i := 0; i < len(argv)-1; i++ {
				if argv[i] == "--assignee" {
					assignee = argv[i+1]
				}
				if argv[i] == "--status" {
					status = argv[i+1]
				}
			}
			return nil, nil
		default:
			return nil, fmt.Errorf("unexpected command %v", argv)
		}
	}

	assigned := dispatchResult(t, root, run, "assign", "work-iaof", "--me", "lead", "--to", "first", "--tracker", "beads")
	if assignee != "first" || len(assignCalls) != 1 {
		t.Fatalf("initial assign: assignee=%q calls=%v", assignee, assignCalls)
	}

	// Non-owner, non-requester actor must still be refused.
	if _, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"move", "work-iaof", "--me", "other", "--to", "second", "--reason", "unauthorized", "--tracker", "beads", "--root", root, "--json"}, run, syncSharedPR)
	}); err == nil {
		t.Fatal("non-owner, non-requester move succeeded, want refusal")
	}
	if secondFiles, err := os.ReadDir(fsq.AgentInboxNew(root, "second")); err != nil || len(secondFiles) != 0 {
		t.Fatalf("refused move delivered mail to second: %v, %v", secondFiles, err)
	}
	if assignee != "first" {
		t.Fatalf("refused move mutated card assignee to %q", assignee)
	}

	// Owner (user) moves the lead-assigned item to second.
	moveArgs := []string{"move", "work-iaof", "--me", "user", "--to", "second", "--reason", "rebalance queue", "--tracker", "beads"}
	moved := dispatchResult(t, root, run, moveArgs...)
	if moved.Opener == "" || moved.Settlement == "" || moved.Notice == "" || moved.Assignee != "second" {
		t.Fatalf("owner move = %+v", moved)
	}
	if assignee != "second" || len(assignCalls) != 2 {
		t.Fatalf("card assignee after move = %q, calls=%v", assignee, assignCalls)
	}
	settle, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "first"), moved.Settlement+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if settle.Header.Context["settled_for"] != "lead" || settle.Header.Context["superseded_by"] != moved.Opener || settle.Header.Context["settlement_reason"] != "rebalance queue" || !slices.Contains(settle.Header.Labels, "settled-through") {
		t.Fatalf("owner settlement = %+v", settle.Header)
	}
	todoB, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "second"), moved.Opener+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if todoB.Header.From != "user" || todoB.Header.Kind != format.KindTodo || todoB.Header.Context[format.TaskRefKey] != "work-iaof" {
		t.Fatalf("destination todo = %+v", todoB.Header)
	}

	// Retrying the same move is a no-op with identical IDs and zero extra writes.
	retry := dispatchResult(t, root, run, moveArgs...)
	if retry.Opener != moved.Opener || retry.Settlement != moved.Settlement || retry.Notice != moved.Notice || retry.Assignee != "second" {
		t.Fatalf("retry = %+v, want same IDs as %+v", retry, moved)
	}
	if len(assignCalls) != 2 {
		t.Fatalf("retry mutated tracker again: calls=%v", assignCalls)
	}
	if firstFiles, err := os.ReadDir(fsq.AgentInboxNew(root, "first")); err != nil || len(firstFiles) != 3 {
		t.Fatalf("first inbox after retry = %v, %v (want original + settle + stop)", firstFiles, err)
	}
	if secondFiles, err := os.ReadDir(fsq.AgentInboxNew(root, "second")); err != nil || len(secondFiles) != 1 {
		t.Fatalf("second inbox after retry = %v, %v (want single todo)", secondFiles, err)
	}

	// Crash-resume: lead assigns a second item to first, user delivers the
	// successor todo to second and stops before settling first; retrying move
	// as user resumes lineage, settles first via settled_for, and stops first.
	a2 := dispatchResult(t, root, dispatchTool, "assign", "work-iaof-resume", "--body", "Resume owner move.", "--me", "lead", "--to", "first", "--tracker", "none")
	b2 := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "second", "--thread", a2.Thread, "--kind", "todo", "--subject", "work-iaof-resume", "--body", "Resume owner move.", "--context", `{"task_ref":"work-iaof-resume"}`, "--json")["id"].(string)
	resumed := dispatchResult(t, root, dispatchTool, "move", "work-iaof-resume", "--me", "user", "--to", "second", "--reason", "resumed by owner", "--tracker", "none")
	if resumed.Opener != b2 || resumed.Settlement == "" || resumed.Notice == "" {
		t.Fatalf("resumed owner move = %+v, want opener %s", resumed, b2)
	}

	// Retry after the new assignee already replied done must reuse the
	// completed move's IDs and recover a failed tracker update while still
	// refusing unauthorized actors and later moves to other seats.
	if err := runReply([]string{"--root", root, "--me", "second", "--id", moved.Opener, "--kind", "status", "--labels", "done", "--body", "Work complete"}); err != nil {
		t.Fatal(err)
	}
	assignee = "first" // simulate a tracker update that failed before retry
	afterDone := dispatchResult(t, root, run, moveArgs...)
	if afterDone.Opener != moved.Opener || afterDone.Settlement != moved.Settlement || afterDone.Notice != moved.Notice || assignee != "second" {
		t.Fatalf("retry after done = %+v (assignee=%q), want same IDs as %+v and assignee=second", afterDone, assignee, moved)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"move", "work-iaof", "--me", "other", "--to", "second", "--reason", "unauthorized", "--tracker", "beads", "--root", root, "--json"}, run, syncSharedPR)
	}); err == nil {
		t.Fatal("unauthorized actor retried completed move, want refusal")
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"move", "work-iaof", "--me", "user", "--to", "other", "--reason", "wrong target", "--tracker", "beads", "--root", root, "--json"}, run, syncSharedPR)
	}); err == nil {
		t.Fatal("move to third seat after completion succeeded, want refusal")
	}

	// Scoped closed-card exception: replaying a completed move on an already
	// closed card does not reopen it, whereas a fresh assign on a closed card
	// still updates the tracker card.
	status = "closed"
	beforeClosedReplay := len(assignCalls)
	_ = dispatchResult(t, root, run, moveArgs...)
	if len(assignCalls) != beforeClosedReplay || status != "closed" {
		t.Fatalf("completed move replay reopened closed card: calls=%d status=%q", len(assignCalls), status)
	}
	status, assignee = "closed", "first"
	_ = dispatchResult(t, root, run, "assign", "work-iaof", "--reopen", "--me", "lead", "--to", "second", "--body", "Reassign closed card.", "--tracker", "beads")
	if status != "in_progress" || assignee != "second" {
		t.Fatalf("fresh assign on closed card skipped tracker update: status=%q assignee=%q", status, assignee)
	}
	_ = assigned
}

// A review found that finish could select another repository's PR and tracker.
func TestDispatchFinishRefusesAnotherProject(t *testing.T) {
	clearSendMailboxTestEnv(t)
	project, other := t.TempDir(), t.TempDir()
	runGitForTest(t, project, "init", "-q")
	runGitForTest(t, other, "init", "-q")
	writeProjectAmqrc(t, project)
	root := filepath.Join(project, ".agent-mail")
	configureSendTestRoot(t, root, "lead", "seat")
	t.Chdir(project)
	dispatchResult(t, root, dispatchTool, "assign", "work-123", "--me", "lead", "--to", "seat", "--body", "Build", "--tracker", "none")

	t.Chdir(other)
	run := func(args []string) ([]byte, error) {
		t.Fatalf("finish called %v from another project", args)
		return nil, nil
	}
	err := dispatchWithTools([]string{"finish", "work-123", "--root", root, "--me", "lead", "--pr", "7", "--tracker", "beads"}, run, syncSharedPR)
	if err == nil || !strings.Contains(err.Error(), "current repository differs from the assignment queue project") {
		t.Fatalf("finish error = %v", err)
	}
	messages, err := os.ReadDir(fsq.AgentInboxNew(root, "seat"))
	if err != nil || len(messages) != 1 {
		t.Fatalf("expected only the original assignment, got %v, %v", messages, err)
	}
}

// An original PR and its merged repair both named the same work item.
func TestDispatchFinishWithTwoLinkedMerges(t *testing.T) {
	const item = "work-123"
	const oid = "1111111111111111111111111111111111111111"
	for _, tc := range []struct {
		name            string
		args            []string
		outcome, reason string
		wantPR          string
		open            bool
	}{
		{"explicit repair", []string{"--pr", "8"}, "gh-8", "Merged example/project#8 at " + oid, "example/project#8", false},
		{"requester disposition", []string{"--disposition", "done", "--reason", "Repair accepted"}, "done", "Repair accepted", "", false},
		{"withdrawn linked PR", []string{"--disposition", "withdrawn", "--reason", "Work cancelled", "--pr", "8"}, "withdrawn", "Work cancelled", "example/project#8", true},
		{"merged withdrawal refused", []string{"--disposition", "withdrawn", "--reason", "Work cancelled", "--pr", "8"}, "reject", "", "", false},
		{"automatic selection", nil, "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := initializedSendMailboxRoot(t, "lead", "seat")
			a := dispatchResult(t, root, dispatchTool, "assign", item, "--body", "Build", "--me", "lead", "--to", "seat", "--tracker", "none")
			run := func(argv []string) ([]byte, error) {
				switch {
				case argv[0] == "git":
					return []byte("https://github.com/example/project.git"), nil
				case slices.Contains(argv, "list"):
					return []byte(`[{"number":7,"body":"Bead: work-123"},{"number":8,"body":"Bead: work-123"}]`), nil
				case slices.Contains(argv, "view") && (argv[3] == "7" || argv[3] == "8"):
					state := "MERGED"
					if tc.open {
						state = "OPEN"
					}
					return []byte(fmt.Sprintf(`{"number":%s,"state":%q,"body":"Bead: work-123","mergeCommit":{"oid":%q},"mergedAt":%q}`, argv[3], state, oid, time.Now().UTC().Format(time.RFC3339))), nil
				default:
					return nil, fmt.Errorf("unexpected command %v", argv)
				}
			}
			args := append([]string{"finish", item, "--me", "lead", "--tracker", "none", "--root", root, "--json"}, tc.args...)
			out, _, err := captureEnvOutput(t, func() error { return dispatchWithTools(args, run, syncSharedPR) })
			var res dispatch.Result
			if parseErr := json.Unmarshal([]byte(out), &res); parseErr != nil {
				t.Fatal(parseErr)
			}
			if tc.outcome == "reject" {
				if err == nil || !strings.Contains(err.Error(), "cannot withdraw merged PR") || res.BusCommitted {
					t.Fatalf("merged withdrawal = %s, %v", out, err)
				}
				return
			}
			if tc.outcome == "" {
				if err == nil || !strings.Contains(out, "ambiguous PR association") || res.BusCommitted {
					t.Fatalf("ambiguous finish = %s, %v", out, err)
				}
				return
			}
			if err != nil || !res.BusClosed || res.Opener != a.Opener {
				t.Fatalf("finish = %s, %v", out, err)
			}
			msg, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "seat"), res.Settlement+".md"))
			if err != nil {
				t.Fatal(err)
			}
			if msg.Header.Context[format.DispatchFinish] != tc.outcome || msg.Header.Subject != tc.reason {
				t.Fatalf("finish decision = %+v", msg.Header)
			}
			gotPR, _ := msg.Header.Context[boardcontract.DispatchPullRequest].(string)
			if gotPR != tc.wantPR {
				t.Fatalf("dispatch PR = %q, want %q", gotPR, tc.wantPR)
			}
		})
	}
}

func TestDispatchFinishRecordsMergeAndRequesterClosesOpenTodo(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "seat", "reviewer")
	const oid = "1111111111111111111111111111111111111111"
	status := "in_progress"
	external, body := "", ""
	closes := 0
	run := func(argv []string) ([]byte, error) {
		switch {
		case argv[0] == "git":
			return []byte("https://github.com/example/project.git"), nil
		case argv[0] == "gh" && slices.Contains(argv, "list"):
			return []byte(`[]`), nil
		case argv[0] == "gh" && slices.Contains(argv, "view"):
			return []byte(fmt.Sprintf(`{"number":7,"state":"MERGED","body":%q,"mergeCommit":{"oid":%q},"mergedAt":%q}`, body, oid, time.Now().UTC().Format(time.RFC3339))), nil
		case slices.Contains(argv, "where"):
			return []byte(`{}`), nil
		case slices.Contains(argv, "list"):
			return []byte(`[{"id":"work-123","status":"` + status + `","assignee":"seat","external_ref":"` + external + `"}]`), nil
		case argv[1] == "close":
			// A tracker enforces its own actor/assignee check on third-party finishes.
			if !slices.Contains(argv, "--force") {
				return nil, fmt.Errorf("cannot close work-123: assignee is seat; reclaim or use --force")
			}
			if len(argv) != 6 || argv[4] != "--reason" || !strings.Contains(argv[5], "finished by reviewer") || !strings.Contains(argv[5], "example/project#7") || !strings.Contains(argv[5], oid) {
				return nil, fmt.Errorf("close missing verified finisher or evidence: %q", argv)
			}
			closes++
			status = "closed"
			return nil, nil
		default:
			return nil, fmt.Errorf("unexpected command %v", argv)
		}
	}
	a := dispatchResult(t, root, run, "assign", "work-123", "--body", "Build", "--me", "lead", "--to", "seat", "--tracker", "beads")
	finishArgs := func(actor string) []string {
		return []string{"finish", "work-123", "--pr", "7", "--me", actor, "--tracker", "beads"}
	}
	finish := func(actor string) dispatch.Result {
		return dispatchResult(t, root, run, finishArgs(actor)...)
	}
	// A third-party finish accepted an unrelated merged PR and closed the tracker card.
	out, _, refusal := captureEnvOutput(t, func() error {
		return dispatchWithTools(append(finishArgs("reviewer"), "--root", root, "--json"), run, syncSharedPR)
	})
	var denied dispatch.Result
	if GetExitCode(refusal) != ExitActionRequired || json.Unmarshal([]byte(out), &denied) != nil || denied.BusCommitted || closes != 0 {
		t.Fatalf("unlinked finish = %s, %v; tracker closes = %d", out, refusal, closes)
	}
	body = "Bead: work-123"
	// A failed tracker write leaves the bus leg committed. Retrying must
	// reuse the first completion notice and finish only the outstanding leg.
	failedRun := func(argv []string) ([]byte, error) {
		if argv[0] == "bd" && argv[1] == "close" {
			return nil, fmt.Errorf("tracker unavailable")
		}
		return run(argv)
	}
	out, _, firstErr := captureEnvOutput(t, func() error {
		return dispatchWithTools(append(finishArgs("reviewer"), "--root", root, "--json"), failedRun, syncSharedPR)
	})
	var first dispatch.Result
	if firstErr == nil || json.Unmarshal([]byte(out), &first) != nil || !first.BusCommitted || first.Notice == "" || first.FailedLeg != "tracker" {
		t.Fatalf("first finish = %s, %v", out, firstErr)
	}
	body, external = "", "gh-7"
	reviewer, retry := finish("reviewer"), finish("reviewer")
	if reviewer.BusClosed || reviewer.Notice != first.Notice || retry.Notice != reviewer.Notice || reviewer.FailedLeg != "" {
		t.Fatalf("reviewer %+v, retry %+v", reviewer, retry)
	}
	n, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "lead"), reviewer.Notice+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(n.Header.Refs, []string{a.Opener}) || !slices.Contains(n.Header.Labels, "done") || !strings.Contains(n.Body, "example/project#7") || !strings.Contains(n.Body, oid) {
		t.Fatalf("completion notice = %+v", n)
	}
	external = ""
	owner := finish("lead")
	again := finish("lead")
	if !owner.BusClosed || !again.BusClosed || owner.Settlement == "" || again.Settlement != "" || closes != 1 {
		t.Fatalf("requester %+v, retry %+v, card closes=%d", owner, again, closes)
	}
}

func TestDispatchLandMergesReviewedHeadAndFinishesAfterSync(t *testing.T) {
	checkDispatchLandFinish(t, nil, "", false)
}

// PR #2081 merged, but a dirty shared checkout prevented the item from finishing.
func TestDispatchLandFinishesWhenCheckoutIsDirty(t *testing.T) {
	checkDispatchLandFinish(t, fmt.Errorf("shared checkout is dirty"), "", false)
}

// A lost merge acknowledgement left an already-merged PR impossible to land.
func TestDispatchLandRecoversLostMergeReply(t *testing.T) {
	t.Run("merge is visible immediately", func(t *testing.T) {
		checkDispatchLandFinish(t, nil, "lost merge reply", false)
	})
	t.Run("merge becomes visible on retry", func(t *testing.T) {
		checkDispatchLandFinish(t, nil, "lost merge reply", true)
	})
}

const landingTestHead = "1111111111111111111111111111111111111111"
const landingTestMerge = "2222222222222222222222222222222222222222"

type landingTestForge struct {
	state, mergeError string
	readUnavailable   bool
	steps             []string
}

func (f *landingTestForge) run(args []string) ([]byte, error) {
	switch {
	case args[0] == "git":
		return []byte("https://github.com/example/project"), nil
	case args[1] == "api":
		return []byte(`{"data":{"repository":{"defaultBranchRef":{"name":"main"},"pullRequest":{"state":"` + f.state + `","baseRefName":"main","headRefOid":"` + landingTestHead + `","mergeStateStatus":"CLEAN","commits":{"nodes":[{"commit":{"oid":"` + landingTestHead + `","statusCheckRollup":{"contexts":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[{"name":"build","databaseId":1,"conclusion":"CANCELLED","isRequired":true},{"name":"build","databaseId":2,"conclusion":"SUCCESS","isRequired":true}]}}}}]}}}}}`), nil
	case args[2] == "view":
		if f.state == "MERGED" && f.readUnavailable {
			return nil, fmt.Errorf("PR read unavailable")
		}
		return []byte(`{"number":7,"state":"` + f.state + `","headRefOid":"` + landingTestHead + `","baseRefName":"main","mergeCommit":{"oid":"` + landingTestMerge + `"},"mergedAt":"` + time.Now().UTC().Format(time.RFC3339) + `"}`), nil
	case slices.Equal(args, []string{"gh", "pr", "merge", "7", "--repo", "example/project", "--squash", "--match-head-commit", landingTestHead}):
		f.state = "MERGED"
		f.steps = append(f.steps, "merge")
		if f.mergeError != "" {
			return nil, errors.New(f.mergeError)
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("unexpected command %v", args)
	}
}

func checkDispatchLandFinish(t *testing.T, syncErr error, mergeError string, retry bool) {
	t.Helper()
	root := initializedSendMailboxRoot(t, "lead", "builder", "reviewer")
	const head = landingTestHead
	const merged = landingTestMerge
	assigned := dispatchResult(t, root, dispatchTool, "assign", "item", "--me", "lead", "--to", "builder", "--body", "Build", "--tracker", "none")
	review := runSendJSONForTest(t, "--root", root, "--me", "reviewer", "--to", "builder", "--thread", assigned.Thread, "--kind", "review_response", "--body", "GO "+head, "--json")["id"]
	forge := landingTestForge{state: "OPEN", readUnavailable: retry, mergeError: mergeError}
	sync := func(pr dispatch.DispatchPR) error {
		if pr.Commit != merged || pr.Base != "main" || pr.Repo != "example/project" {
			t.Fatalf("sync %+v", pr)
		}
		forge.steps = append(forge.steps, "sync")
		return syncErr
	}
	land := func() error {
		return dispatchWithTools([]string{"land", "item", "--me", "lead", "--root", root, "--pr", "7", "--head", head, "--tracker", "none", "--json"}, forge.run, sync)
	}
	if retry {
		out, _, err := captureEnvOutput(t, land)
		var result dispatch.Result
		if err == nil || json.Unmarshal([]byte(out), &result) != nil || result.Landing == nil || result.Landing.Merged || result.BusCommitted {
			t.Fatalf("unconfirmed merge: %s, %v", out, err)
		}
		forge.readUnavailable = false
	}
	out, _, err := captureEnvOutput(t, land)
	if err != nil {
		t.Fatalf("land: %v: %s", err, out)
	}
	var result dispatch.Result
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	got := result.Landing
	if got == nil || got.Review != review || !got.Evidence || !got.Merged || got.Synced != (syncErr == nil) || !got.Finished || !result.BusClosed || result.Settlement == "" || !slices.Equal(forge.steps, []string{"merge", "sync"}) {
		t.Fatalf("steps %v, result %+v, landing %+v", forge.steps, result, got)
	}
	if syncErr != nil && got.SyncError != syncErr.Error() {
		t.Errorf("sync error = %q, want %q", got.SyncError, syncErr)
	}
}

// Happy path for agent-message-queue-7p97: dispatch land closes only the
// landing reviewer's own open review request bound to the landed head (owner
// authority), leaves other seats' requests and older-head requests open, and
// is replay-safe on rerun.
func TestDispatchLandSettlesOnlyLandingReviewerRequests(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "builder", "reviewer", "other")
	const item = "demo-item"
	const head = landingTestHead
	const olderHead = "2222222222222222222222222222222222222222"

	assigned := dispatchResult(t, root, dispatchTool, "assign", item, "--me", "lead", "--to", "builder", "--body", "Build", "--tracker", "none")
	// Reviewer holds an open request on the landed head in a P2P thread, and
	// approves on the work thread, so the P2P request is still open at land.
	ownCurrent := runSendJSONForTest(t, "--root", root, "--me", "builder", "--to", "reviewer",
		"--thread", "p2p/builder__reviewer", "--kind", "review_request", "--subject", "Review current",
		"--context", `{"handoff":{"commit":"`+head+`","reviewer":"reviewer"},"task_ref":"`+item+`"}`, "--body", "current head", "--json")["id"].(string)
	ownOlder := runSendJSONForTest(t, "--root", root, "--me", "builder", "--to", "reviewer",
		"--thread", "topic/older", "--kind", "review_request", "--subject", "Review older",
		"--context", `{"handoff":{"commit":"`+olderHead+`","reviewer":"reviewer"}}`, "--body", "older head", "--json")["id"].(string)
	otherCurrent := runSendJSONForTest(t, "--root", root, "--me", "builder", "--to", "other",
		"--thread", "p2p/builder__other", "--kind", "review_request", "--subject", "Review other",
		"--context", `{"handoff":{"commit":"`+head+`","reviewer":"other"},"task_ref":"`+item+`"}`, "--body", "other seat", "--json")["id"].(string)
	runSendJSONForTest(t, "--root", root, "--me", "reviewer", "--to", "builder", "--thread", assigned.Thread, "--kind", "review_response", "--body", "GO "+head, "--json")

	forge := landingTestForge{state: "OPEN"}
	run := func(args []string) ([]byte, error) {
		if len(args) > 2 && args[0] == "gh" && args[1] == "pr" && args[2] == "list" {
			return []byte(`[{"number":7,"state":"` + forge.state + `","body":"Bead: ` + item + `"}]`), nil
		}
		raw, err := forge.run(args)
		if err == nil && len(args) > 2 && args[2] == "view" {
			raw = []byte(strings.Replace(string(raw), `{"number":7,`, `{"number":7,"body":"Bead: `+item+`",`, 1))
		}
		return raw, err
	}
	sync := func(pr dispatch.DispatchPR) error { return nil }
	land := func() dispatch.Result {
		out, _, err := captureEnvOutput(t, func() error {
			return dispatchWithTools([]string{"land", item, "--me", "reviewer", "--root", root, "--pr", "7", "--head", head, "--tracker", "none", "--json"}, run, sync)
		})
		if err != nil {
			t.Fatalf("land: %v\n%s", err, out)
		}
		var res dispatch.Result
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("decode land result: %v\n%s", err, out)
		}
		return res
	}

	first := land()
	if first.Landing == nil || !slices.Equal(first.Landing.SettledReviews, []string{ownCurrent}) {
		t.Fatalf("first land settled_reviews = %+v, want [%s]", first.Landing, ownCurrent)
	}
	// Replay must not emit a duplicate settlement.
	second := land()
	if second.Landing == nil || len(second.Landing.SettledReviews) != 0 {
		t.Fatalf("replay land settled_reviews = %+v, want empty", second.Landing)
	}

	scan, red, err := thread.ScanObligations([]thread.ScanRoot{{Root: root}}, time.Time{}, nil)
	if err != nil || len(scan.Entries) == 0 {
		t.Fatalf("ScanObligations: err=%v entries=%d", err, len(scan.Entries))
	}
	openByID := map[string]bool{}
	for _, ob := range red.Obligations {
		openByID[ob.Opener.ID] = ob.Open()
	}
	if openByID[ownCurrent] {
		t.Fatalf("landing reviewer's own bound request %s stayed open", ownCurrent)
	}
	if !openByID[ownOlder] {
		t.Fatalf("older-head request %s was unexpectedly closed", ownOlder)
	}
	if !openByID[otherCurrent] {
		t.Fatalf("other seat's request %s was closed by a third party", otherCurrent)
	}
}

// Regression (agent-message-queue-6pot): after a reopen, a third-party finish must not reuse the previous
// assignment's merge; a merge belonging to the new assignment still finishes.
func TestDispatchFinishRejectsPreviousAssignmentMerge(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "builder", "reviewer")
	const oid = "1111111111111111111111111111111111111111"
	mergedAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	run := func(argv []string) ([]byte, error) {
		switch {
		case argv[0] == "git":
			return []byte("https://github.com/example/project.git"), nil
		case argv[0] == "gh" && slices.Contains(argv, "list"):
			return []byte(`[{"number":7,"body":"Bead: work-123"}]`), nil
		case argv[0] == "gh" && slices.Contains(argv, "view"):
			return []byte(fmt.Sprintf(`{"number":7,"state":"MERGED","body":"Bead: work-123","mergeCommit":{"oid":%q},"mergedAt":%q}`, oid, mergedAt)), nil
		default:
			return dispatchTool(argv)
		}
	}
	first := dispatchResult(t, root, run, "assign", "work-123", "--body", "Build", "--me", "lead", "--to", "builder", "--tracker", "none")
	if err := runReply([]string{"--root", root, "--me", "lead", "--id", first.Opener, "--kind", "status", "--labels", "done", "--body", "First generation complete."}); err != nil {
		t.Fatal(err)
	}
	second := dispatchResult(t, root, run, "assign", "work-123", "--body", "Build again", "--me", "lead", "--to", "builder", "--tracker", "none", "--reopen")
	finish := func() (dispatch.Result, error) {
		out, _, err := captureEnvOutput(t, func() error {
			return dispatchWithTools([]string{"finish", "work-123", "--root", root, "--me", "reviewer", "--pr", "7", "--tracker", "none", "--json"}, run, syncSharedPR)
		})
		var result dispatch.Result
		if json.Unmarshal([]byte(out), &result) != nil {
			t.Fatalf("invalid finish result %q", out)
		}
		return result, err
	}
	result, err := finish()
	if GetExitCode(err) != ExitActionRequired || result.BusCommitted || !strings.Contains(err.Error(), "before the current assignment") {
		t.Fatalf("stale finish = %+v, %v", result, err)
	}
	mergedAt = time.Now().UTC().Add(time.Second).Format(time.RFC3339)
	result, err = finish()
	if err != nil || !result.BusCommitted || result.Notice == "" || result.Opener != second.Opener {
		t.Fatalf("current finish = %+v, %v", result, err)
	}
}

func TestDispatchBudgetHoldsPullAndRecordsForcedAssignment(t *testing.T) {
	root := pullTestQueue(t)
	config := `{"0123456789abcdef0123456789abcdef":{"seats":["seat"],"5h":{"target":60,"reserve":1},"7d":{"target":60,"reserve":0.25}}}`
	if _, err := fsq.WriteStateFile(root, "meta/dispatch-budget.json", []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	cards := pullTestCards{{ID: "work-123", Title: "Parser", Status: "open", Labels: []string{"fleet"}}}
	_, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"next", "--me", "seat", "--root", root}, cards.run, syncSharedPR)
	})
	if err == nil || !strings.Contains(err.Error(), "refresh board usage") || cards[0].Assignee != "" {
		t.Fatalf("pull %v: %v", cards, err)
	}
	result := dispatchResult(t, root, nil, "assign", "work-123", "--tracker", "none", "--me", "lead", "--to", "seat", "--body", "Build the parser.", "--force-budget", "urgent repair")
	m, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "seat"), result.Opener+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Header.Context["force_budget"] != "urgent repair" || m.Header.Context["budget_reservation"] == nil {
		t.Fatal(m.Header.Context)
	}
	dispatchResult(t, root, nil, "finish", "work-123", "--me", "lead", "--tracker", "none", "--disposition", "done", "--reason", "repaired")
}
