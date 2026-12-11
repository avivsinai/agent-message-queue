package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type generationCard struct {
	assignee   string
	status     string
	failUpdate bool
}

func (c *generationCard) run(argv []string) ([]byte, error) {
	switch {
	case slices.Contains(argv, "where"):
		return []byte(`{"path":"project/.beads"}`), nil
	case slices.Contains(argv, "list"):
		id := "work-123"
		if at := slices.Index(argv, "--id"); at >= 0 {
			id = argv[at+1]
		}
		return json.Marshal([]map[string]string{{"id": id, "status": c.status, "assignee": c.assignee}})
	case argv[1] == "update":
		if c.failUpdate {
			return nil, fmt.Errorf("tracker update unavailable")
		}
		c.assignee = argv[slices.Index(argv, "--assignee")+1]
		c.status = argv[slices.Index(argv, "--status")+1]
		return nil, nil
	case argv[1] == "close":
		c.status = "closed"
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected tracker command %v", argv)
}

func generationCommand(t *testing.T, root string, c *generationCard, args ...string) (dispatch.Result, error) {
	t.Helper()
	args = append(args, "--root", root, "--me", "lead", "--tracker", "beads", "--json")
	out, _, err := captureEnvOutput(t, func() error { return dispatchWithTools(args, c.run, syncSharedPR) })
	var r dispatch.Result
	if jsonErr := json.Unmarshal([]byte(out), &r); jsonErr != nil {
		t.Fatalf("dispatch %v: %v; invalid result %q: %v", args, err, out, jsonErr)
	}
	return r, err
}

func generationDone(t *testing.T, root, seat, opener string) {
	t.Helper()
	if err := runReply([]string{"--root", root, "--me", seat, "--id", opener, "--kind", "status", "--labels", "done", "--body", "Completed."}); err != nil {
		t.Fatal(err)
	}
}

// Dispatch retry review: the first tracker write failed, then the builder completed the delivered todo.
func TestDispatchAssignNeedsReopenAfterCompletion(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "first")
	card := &generationCard{status: "open", failUpdate: true}
	args := []string{"assign", "work-123", "--to", "first", "--body", "Build."}
	a, err := generationCommand(t, root, card, args...)
	if err == nil || a.FailedLeg != "tracker" || a.Opener == "" {
		t.Fatalf("first assign = %+v, %v", a, err)
	}
	generationDone(t, root, "first", a.Opener)
	card.failUpdate = false
	retry, err := generationCommand(t, root, card, args...)
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), a.Opener) || !strings.Contains(err.Error(), "--reopen") || retry.BusCommitted || card.assignee != "" {
		t.Fatalf("assign retry = %+v, %v; previous opener %s, card %q", retry, err, a.Opener, card.assignee)
	}
	reopened, err := generationCommand(t, root, card, append(args, "--reopen")...)
	if err != nil || reopened.Opener == "" || reopened.Opener == a.Opener || card.assignee != "first" {
		t.Fatalf("explicit reopen = %+v, %v; previous opener %s, card %q", reopened, err, a.Opener, card.assignee)
	}
}

// Dispatch retry review: a move or finish prepared for the first seat changed the third seat's assignment.
func TestDispatchDelayedCommandPreservesNewerAssignment(t *testing.T) {
	for _, action := range []string{"move", "finish"} {
		t.Run(action, func(t *testing.T) {
			root := initializedSendMailboxRoot(t, "lead", "first", "second", "third")
			card := &generationCard{status: "open"}
			a, err := generationCommand(t, root, card, "assign", "work-123", "--to", "first", "--body", "Build.")
			if err != nil {
				t.Fatal(err)
			}
			move := []string{"move", "work-123", "--to", "second", "--reason", "First handoff", "--expect", a.Opener}
			b, err := generationCommand(t, root, card, move...)
			if err != nil {
				t.Fatal(err)
			}
			c, err := generationCommand(t, root, card, "move", "work-123", "--to", "third", "--reason", "Second handoff", "--expect", b.Opener)
			if err != nil {
				t.Fatal(err)
			}
			args := move
			if action == "finish" {
				args = []string{"finish", "work-123", "--disposition", "withdrawn", "--reason", "Original work cancelled", "--expect", a.Opener}
			}
			result, err := generationCommand(t, root, card, args...)
			if err == nil {
				if action == "finish" || result.Opener != b.Opener || result.Settlement != b.Settlement || result.Notice != b.Notice {
					t.Fatalf("stale %s succeeded: %+v; original %s, newest %s, card %q/%s", action, result, a.Opener, c.Opener, card.assignee, card.status)
				}
			} else if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), c.Opener) {
				t.Fatalf("stale %s: %v; current opener %s", action, err, c.Opener)
			}
			if card.assignee != "third" || card.status != "in_progress" {
				t.Fatalf("stale %s changed card: %+v", action, card)
			}
		})
	}
}

// Dispatch retry review: A finished after B received the successor but before the move settled A.
func TestDispatchMoveResumesAfterPredecessorRepliesDone(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "first", "second")
	card := &generationCard{status: "open"}
	a, err := generationCommand(t, root, card, "assign", "work-123", "--to", "first", "--body", "Build.")
	if err != nil {
		t.Fatal(err)
	}
	// Fail the settle delivery after the successor's inbox write. The
	// successor and its lineage come from the real move command.
	tmp := fsq.AgentInboxTmp(root, "first")
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, nil, 0600); err != nil {
		t.Fatal(err)
	}
	move := []string{"move", "work-123", "--to", "second", "--reason", "Handoff", "--expect", a.Opener}
	partial, err := generationCommand(t, root, card, move...)
	if err == nil || !partial.BusCommitted || partial.Opener == "" || partial.FailedLeg != "settle" {
		t.Fatalf("interrupted move = %+v, %v", partial, err)
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	b := partial.Opener
	generationDone(t, root, "first", a.Opener)
	retry, err := generationCommand(t, root, card, move...)
	if err != nil || retry.Opener != b || retry.Notice == "" || card.assignee != "second" {
		t.Fatalf("retry = %+v, %v; successor %s, card %q", retry, err, b, card.assignee)
	}
	stop, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "first"), retry.Notice+".md"))
	if err != nil || !slices.Contains(stop.Header.Labels, "moved") || !slices.Contains(stop.Header.Refs, a.Opener) {
		t.Fatalf("stop notice = %+v, %v", stop, err)
	}
}

// Cross-session dispatch review: two queue roots wrote competing assignments to one tracker card.
func TestDispatchAssignPreservesWorkInAnotherQueue(t *testing.T) {
	alpha := initializedSendMailboxRoot(t, "lead", "first")
	beta := initializedSendMailboxRoot(t, "lead", "second")
	card := &generationCard{status: "open"}
	_, err := generationCommand(t, alpha, card, "assign", "work-123", "--to", "first", "--body", "Build.")
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"assign", "work-123", "--to", "second", "--body", "Build."}
	ret, err := generationCommand(t, beta, card, args...)
	if GetExitCode(err) != ExitActionRequired || ret.BusCommitted || card.assignee != "first" || !strings.Contains(err.Error(), "first") {
		t.Fatalf("second queue assign = %+v, %v; card %q", ret, err, card.assignee)
	}
	files, err := os.ReadDir(fsq.AgentInboxNew(beta, "second"))
	if err != nil || len(files) != 0 {
		t.Fatalf("second inbox = %v, %v", files, err)
	}
	override, err := generationCommand(t, beta, card, append(args, "--reopen")...)
	if err != nil || override.Opener == "" || card.assignee != "second" {
		t.Fatalf("explicit assignment in second queue = %+v, %v; card %q", override, err, card.assignee)
	}
}

// Dispatch review: the builder's done reply closed the bus while the card still needed finishing.
func TestDispatchFinishExpectedAssignmentAfterBuilderDone(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "first")
	card := &generationCard{status: "open"}
	assigned, err := generationCommand(t, root, card, "assign", "work-123", "--to", "first", "--body", "Build.")
	if err != nil {
		t.Fatal(err)
	}
	generationDone(t, root, "first", assigned.Opener)
	run := func(argv []string) ([]byte, error) {
		switch {
		case argv[0] == "git":
			return []byte("https://github.com/example/project.git"), nil
		case argv[0] == "gh" && slices.Contains(argv, "list"):
			return []byte("[]"), nil
		case argv[0] == "gh" && slices.Contains(argv, "view"):
			return []byte(fmt.Sprintf(`{"number":7,"state":"MERGED","mergeCommit":{"oid":"1111111111111111111111111111111111111111"},"mergedAt":%q}`, time.Now().UTC().Format(time.RFC3339))), nil
		default:
			return card.run(argv)
		}
	}
	finished := dispatchResult(t, root, run, "finish", "work-123", "--me", "lead", "--pr", "7", "--expect", assigned.Opener, "--tracker", "beads")
	if !finished.BusClosed || finished.Opener != assigned.Opener || card.status != "closed" {
		t.Fatalf("finish after builder done = %+v, card status = %q", finished, card.status)
	}
}

// Installed owner Move left the original requester unable to finish the successor.
func TestDispatchOriginalRequesterFinishesAfterOwnerMove(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "user", "first", "second")
	card := &generationCard{status: "open"}
	run := func(argv []string) ([]byte, error) {
		if argv[0] == "git" {
			return []byte("https://github.com/example/project.git"), nil
		}
		if argv[0] == "gh" && slices.Contains(argv, "list") {
			return []byte("[]"), nil
		}
		return card.run(argv)
	}
	dispatchResult(t, root, run, "assign", "work-123", "--me", "lead", "--to", "first", "--body", "Build.", "--tracker", "beads")
	moved := dispatchResult(t, root, run, "move", "work-123", "--me", "user", "--to", "second", "--reason", "Transfer the work.", "--tracker", "beads")
	finish := dispatchResult(t, root, run, "finish", "work-123", "--me", "lead", "--expect", moved.Opener, "--disposition", "done", "--reason", "Work complete.", "--tracker", "beads")
	if !finish.BusClosed || card.status != "closed" || finish.Opener != moved.Opener {
		t.Fatalf("finish = %+v; card = %+v", finish, card)
	}
	notice, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "user"), finish.Notice+".md"))
	if err != nil || notice.Header.From != "lead" || !slices.Contains(notice.Header.Refs, moved.Opener) {
		t.Fatalf("owner's notice = %+v, %v", notice, err)
	}
	// Read the retained obligation again rather than trusting the command result.
	replay := dispatchResult(t, root, run, "finish", "work-123", "--me", "lead", "--expect", moved.Opener, "--disposition", "done", "--reason", "Work complete.", "--tracker", "beads")
	if !replay.BusClosed || replay.Settlement != finish.Settlement || replay.Notice != finish.Notice {
		t.Fatalf("retained settlement = %+v; first = %+v", replay, finish)
	}
}
