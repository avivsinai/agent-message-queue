package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
	if first.Tracker != "none" || first.Opener != m.Header.ID || second.Opener != first.Opener || m.Header.Context[format.TaskRefKey] != args[1] || strings.TrimSuffix(m.Body, "\n") != "Build the parser." || !strings.HasPrefix(m.Header.Thread, "work/") {
		t.Fatalf("assignment %+v, retry %+v, message %+v", first, second, m)
	}
}

func TestDispatchAssignHydratesAndUpdatesCard(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "seat")
	var updates [][]string
	run := func(argv []string) ([]byte, error) {
		switch {
		case slices.Contains(argv, "where"):
			return []byte(`{"path":"/project/.beads"}`), nil
		case slices.Contains(argv, "list"):
			return []byte(`[{"id":"work-123","title":"Parser","description":"Implement the parser.","status":"open"}]`), nil
		case argv[1] == "update":
			updates = append(updates, argv)
			return nil, nil
		default:
			return nil, fmt.Errorf("unexpected command %v", argv)
		}
	}
	res := dispatchResult(t, root, run, "assign", "work-123", "--me", "lead", "--to", "seat", "--tracker", "beads")
	m, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "seat"), res.Opener+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Tracker != "beads" || m.Header.Subject != "Parser" || strings.TrimSuffix(m.Body, "\n") != "Implement the parser." || len(updates) != 1 || !slices.Equal(updates[0], []string{"bd", "update", "work-123", "--assignee", "seat", "--status", "in_progress"}) {
		t.Fatalf("card assignment %+v, message %+v, updates %v", res, m, updates)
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
			return []byte(fmt.Sprintf(`{"number":7,"state":"MERGED","body":%q,"mergeCommit":{"oid":%q}}`, body, oid)), nil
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
	checkDispatchLandFinish(t, nil)
}

// PR #2081 merged, but a dirty shared checkout prevented the item from finishing.
func TestDispatchLandFinishesWhenCheckoutIsDirty(t *testing.T) {
	checkDispatchLandFinish(t, fmt.Errorf("shared checkout is dirty"))
}

func checkDispatchLandFinish(t *testing.T, syncErr error) {
	t.Helper()
	root := initializedSendMailboxRoot(t, "lead", "builder", "reviewer")
	const head = "1111111111111111111111111111111111111111"
	const merged = "2222222222222222222222222222222222222222"
	assigned := dispatchResult(t, root, dispatchTool, "assign", "item", "--me", "lead", "--to", "builder", "--body", "Build", "--tracker", "none")
	review := runSendJSONForTest(t, "--root", root, "--me", "reviewer", "--to", "builder", "--thread", assigned.Thread, "--kind", "review_response", "--body", "GO "+head, "--json")["id"]
	state := "OPEN"
	var steps []string
	run := func(args []string) ([]byte, error) {
		switch {
		case args[0] == "git":
			return []byte("https://github.com/example/project"), nil
		case args[1] == "api":
			return []byte(`{"data":{"repository":{"defaultBranchRef":{"name":"main"},"pullRequest":{"state":"OPEN","baseRefName":"main","headRefOid":"` + head + `","mergeStateStatus":"CLEAN","commits":{"nodes":[{"commit":{"oid":"` + head + `","statusCheckRollup":{"contexts":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[{"name":"build","databaseId":1,"conclusion":"CANCELLED","isRequired":true},{"name":"build","databaseId":2,"conclusion":"SUCCESS","isRequired":true}]}}}}]}}}}}`), nil
		case args[2] == "view":
			return []byte(`{"number":7,"state":"` + state + `","headRefOid":"` + head + `","baseRefName":"main","mergeCommit":{"oid":"` + merged + `"}}`), nil
		case slices.Equal(args, []string{"gh", "pr", "merge", "7", "--repo", "example/project", "--squash", "--match-head-commit", head}):
			state = "MERGED"
			steps = append(steps, "merge")
			return nil, nil
		default:
			return nil, fmt.Errorf("unexpected command %v", args)
		}
	}
	sync := func(pr source.DispatchPR) error {
		if pr.Commit != merged || pr.Base != "main" || pr.Repo != "example/project" {
			t.Fatalf("sync %+v", pr)
		}
		steps = append(steps, "sync")
		return syncErr
	}
	out, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"land", "item", "--me", "lead", "--root", root, "--pr", "7", "--head", head, "--tracker", "none", "--json"}, run, sync)
	})
	if err != nil {
		t.Fatalf("land: %v: %s", err, out)
	}
	var result dispatch.Result
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	got := result.Landing
	if got == nil || got.Review != review || !got.Evidence || !got.Merged || got.Synced != (syncErr == nil) || !got.Finished || !result.BusClosed || result.Settlement == "" || !slices.Equal(steps, []string{"merge", "sync"}) {
		t.Fatalf("steps %v, result %+v, landing %+v", steps, result, got)
	}
	if syncErr != nil && got.SyncError != syncErr.Error() {
		t.Errorf("sync error = %q, want %q", got.SyncError, syncErr)
	}
}
