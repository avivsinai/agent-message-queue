package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestDispatchNextReportsPullToRequester(t *testing.T) {
	root := pullTestQueue(t)
	cards := pullTestCards{{ID: "work-123", Title: "Parser", Description: "Build the parser.", Status: "open", Labels: []string{"fleet"}}}
	result := dispatchResult(t, root, cards.run, "next", "--me", "seat")
	if result.Item != cards[0].ID || cards[0].Assignee != "seat" {
		t.Fatalf("pull %+v, card %+v", result, cards[0])
	}
	opener, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "seat"), result.Opener+".md"))
	if err != nil {
		t.Fatal(err)
	}
	notice, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "lead"), result.Notice+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if opener.Header.From != "seat" || opener.Header.Subject != "Parser" || opener.Header.Thread != format.DispatchThreadID(cards[0].ID) || notice.Header.Thread != opener.Header.Thread || !slices.Equal(notice.Header.Refs, []string{result.Opener}) {
		t.Fatalf("opener %+v, notice %+v", opener.Header, notice.Header)
	}
	if !strings.HasSuffix(opener.Body, "\nBead: work-123\n") || !strings.HasSuffix(notice.Body, "\nBead: work-123\n") {
		t.Fatalf("assignment bodies lack the PR trailer: opener=%q notice=%q", opener.Body, notice.Body)
	}
	// The assignment notice must leave the seat's work open; a later result goes to the lead.
	roots := []thread.ScanRoot{threadOpenScanRoot(root)}
	checkPull := func(closed bool) {
		t.Helper()
		scan, err := thread.CollectAll(roots, time.Time{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		obs := thread.ReduceObligations(roots, scan.Entries, time.Time{}, nil).Obligations
		if len(obs) != 1 || obs[0].Owner.Handle != "seat" || obs[0].Requester.Handle != "lead" || obs[0].Closed != closed {
			t.Fatalf("expected seat obligation to lead (closed=%t), got %+v", closed, obs)
		}
	}
	checkPull(false)
	_, _, err = captureEnvOutput(t, func() error {
		return runReply([]string{"--root", root, "--me", "seat", "--id", result.Opener, "--kind", "status", "--labels", "done", "--body", "Parser delivered."})
	})
	if err != nil {
		t.Fatal(err)
	}
	checkPull(true)
}

func TestDispatchNextPrintsPRTrailer(t *testing.T) {
	root := pullTestQueue(t)
	cards := pullTestCards{{ID: "work-123", Title: "Parser", Description: "Build the parser.", Status: "open", Labels: []string{"fleet"}}}
	stdout, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, cards.run, syncSharedPR)
	})
	if err != nil || !strings.Contains(stdout, "End the PR body with: Bead: work-123\n") {
		t.Fatalf("dispatch next output = %q, err = %v", stdout, err)
	}
}

func TestDispatchNextReportsSizeAndPriority(t *testing.T) {
	root := pullTestQueue(t)
	cards := make(pullTestCards, 10)
	for i := range cards {
		estimate := 400
		priority := 1
		if i > 0 {
			estimate = i * 10
			priority = 2
		}
		cards[i] = dispatch.Card{ID: fmt.Sprintf("work-%03d", i), Title: "Parser", Status: "open", Priority: priority, EstimatedMinutes: &estimate, Labels: []string{"fleet"}}
	}
	run := func(argv []string) ([]byte, error) {
		if slices.Contains(argv, "list") && slices.Contains(argv, "--all") && !slices.Contains(argv, "--id") {
			return json.Marshal(cards)
		}
		return cards.run(argv)
	}
	stdout, stderr, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"next", "--root", root, "--me", "seat", "--json"}, run, syncSharedPR)
	})
	if err != nil {
		t.Fatalf("dispatch next with outlier estimate: %v (%s; %s)", err, stdout, stderr)
	}
	var result dispatch.Result
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("dispatch result %q: %v", stdout, err)
	}
	if result.Item != "work-000" || result.Priority == nil || *result.Priority != 1 || result.EstimatedMinutes == nil || *result.EstimatedMinutes != 400 || !strings.Contains(stderr, "warning: work-000 has estimate 400 minutes, above 3x the project median (55 minutes); split oversized work at creation.") || strings.Count(stderr, "warning:") != 1 {
		t.Fatalf("size result %+v, warnings %q", result, stderr)
	}
}

func TestDispatchNextTriesAnotherItemAfterClaimRace(t *testing.T) {
	root := pullTestQueue(t)
	cards := pullTestCards{{ID: "work-123", Title: "First", Status: "open", Labels: []string{"fleet"}}, {ID: "work-456", Title: "Second", Status: "open", Labels: []string{"fleet"}}}
	run := func(argv []string) ([]byte, error) {
		if slices.Contains(argv, "--claim") && argv[2] == cards[0].ID {
			// A different seat wins in Beads after the ready read and before our claim.
			cards[0].Assignee, cards[0].Status = "other", "in_progress"
			return nil, &exec.ExitError{Stderr: []byte(`{"failed":[{"id":"work-123","error":"updating issue: issue already claimed by other"}]}`)}
		}
		return cards.run(argv)
	}
	result := dispatchResult(t, root, run, "next", "--me", "seat")
	if result.Item != "work-456" || cards[0].Assignee != "other" || cards[1].Assignee != "seat" {
		t.Fatalf("pull %+v, cards %+v", result, cards)
	}
}

type pullTestCards []dispatch.Card

func (cards pullTestCards) run(argv []string) ([]byte, error) {
	switch {
	case slices.Contains(argv, "where"):
		return []byte(`{"path":".beads"}`), nil
	case slices.Contains(argv, "--claim"):
		for i, c := range cards {
			if c.ID == argv[2] && c.Assignee == "" {
				cards[i].Assignee = argv[slices.Index(argv, "--actor")+1]
				cards[i].Status = "in_progress"
				return json.Marshal(cards[i : i+1])
			}
		}
	case slices.Contains(argv, "--id"):
		for i, c := range cards {
			if c.ID == argv[slices.Index(argv, "--id")+1] {
				return json.Marshal(cards[i : i+1])
			}
		}
	case slices.Contains(argv, "--assignee"):
		return []byte("[]"), nil
	case slices.Equal(argv, []string{"bd", "--readonly", "--sandbox", "list", "--status", "in_progress", "--limit", "0", "--json"}):
		rows := pullTestCards{}
		for _, card := range cards {
			if card.Status == "in_progress" {
				rows = append(rows, card)
			}
		}
		return json.Marshal(rows)
	case slices.Contains(argv, "ready") && slices.Contains(argv, "--unassigned") && slices.Contains(argv, "fleet"):
		var rows pullTestCards
		for _, c := range cards {
			if c.Assignee == "" && slices.Contains(c.Labels, "fleet") && (!slices.Contains(argv, "--exclude-type") || c.IssueType != "epic") {
				rows = append(rows, c)
			}
		}
		return json.Marshal(rows)
	}
	return nil, fmt.Errorf("unexpected Beads command %v", argv)
}

func pullTestQueue(t *testing.T) string {
	t.Helper()
	root := initializedSendMailboxRoot(t, "seat", "lead", "other")
	if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}

// The installed command refused a pull because of months-old todos that
// thread open and thread settle could no longer see.
func TestDispatchNextBlocksOnlyCurrentWorkAndReviews(t *testing.T) {
	root := pullTestQueue(t)
	now := time.Now()
	messages := []threadOpenMessage{
		{name: "archived", thread: "old", kind: format.KindTodo, from: "lead", to: "seat", age: thread.DefaultObligationMaxAge + time.Hour},
		{name: "question", thread: "question", kind: format.KindQuestion, from: "lead", to: "seat", age: 3 * time.Hour},
		{name: "work", thread: "build", kind: format.KindTodo, from: "lead", to: "seat", age: 2 * time.Hour},
		{name: "review", thread: "review", kind: format.KindReviewRequest, from: "lead", to: "seat", age: time.Hour},
	}
	ids, _ := writeThreadOpenMessages(t, root, messages, func(_ int, m threadOpenMessage) time.Time { return now.Add(-m.age) })
	cards := pullTestCards{{ID: "work-123", Title: "Parser", Status: "open", Labels: []string{"fleet"}}}
	_, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, cards.run, syncSharedPR)
	})
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("expected busy seat, got %v", err)
	}
	for _, name := range []string{"work", "review"} {
		if !strings.Contains(err.Error(), ids[name]) {
			t.Fatalf("missing %s in %v", name, err)
		}
	}
	if strings.Contains(err.Error(), ids["archived"]) || strings.Contains(err.Error(), ids["question"]) || cards[0].Assignee != "" {
		t.Fatalf("refusal %v, card %+v", err, cards[0])
	}
	topics := map[string]string{"work": "build", "review": "review"}
	for _, name := range []string{"work", "review"} {
		ownerClose := "amq reply --me seat --id " + ids[name] + " --kind status --labels closed --notify wake --body '<reason>'"
		requesterSettle := "amq thread settle --me lead --thread " + topics[name] + " --owed-by seat --older-than 0"
		ownerLineAt := strings.Index(err.Error(), ids[name]+"\": owner closes with ")
		if ownerLineAt < 0 {
			t.Fatalf("missing blocking request %s: %v", name, err)
		}
		line := err.Error()[ownerLineAt:]
		if next := strings.IndexByte(line, '\n'); next >= 0 {
			line = line[:next]
		}
		ownerAt := strings.Index(line, ownerClose)
		requesterAt := strings.Index(line, requesterSettle)
		if ownerAt < 0 || requesterAt <= ownerAt {
			t.Fatalf("blocking request needs its own closing command first: ownerAt=%d requesterAt=%d owner=%q requester=%q error=%v", ownerAt, requesterAt, ownerClose, requesterSettle, err)
		}
	}
	// The seat cannot act as the retired requester under its pinned identity.
	// Its own closing reply opens the next coordinated pull by itself.
	_, _, closeErr := captureEnvOutput(t, func() error {
		return runReply([]string{"--root", root, "--me", "seat", "--id", ids["work"], "--kind", "status", "--labels", "closed", "--notify", "wake", "--body", "request closed"})
	})
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	cmd := "amq thread settle --me lead --thread review --owed-by seat --older-than 0"
	if _, _, settleErr := captureEnvOutput(t, func() error { return runThread(append(strings.Fields(cmd)[2:], "--root", root)) }); settleErr != nil {
		t.Fatal(settleErr)
	}
	result := dispatchResult(t, root, cards.run, "next", "--me", "seat")
	if result.Item != cards[0].ID || cards[0].Assignee != "seat" {
		t.Fatalf("pull %+v, card %+v", result, cards[0])
	}
}

func TestDispatchNextDoesNotOfferAnEpic(t *testing.T) {
	root := pullTestQueue(t)
	cards := pullTestCards{
		{ID: "work-200", Title: "Epic", Status: "open", IssueType: "epic", Labels: []string{"fleet"}},
		{ID: "work-123", Title: "Parser", Status: "open", Labels: []string{"fleet"}},
	}
	result := dispatchResult(t, root, cards.run, "next", "--me", "seat")
	if result.Item != "work-123" || cards[0].Assignee != "" || cards[1].Assignee != "seat" {
		t.Fatalf("pull %+v, cards %+v", result, cards)
	}
}

// Issue #3144: an epic and a blocked task prevented a seat from pulling work.
func TestDispatchNextExcludesEpicsAndBlockedTasks(t *testing.T) {
	root := pullTestQueue(t)
	cards := pullTestCards{
		{ID: "work-123", Title: "Parser", Status: "open", Labels: []string{"fleet"}},
		{ID: "work-300", Title: "Blocked", Status: "open"},
	}
	dispatchResult(t, root, cards.run, "assign", "work-300", "--me", "lead", "--to", "seat", "--tracker", "beads", "--body", "Wait for the blocker.")
	run := func(argv []string) ([]byte, error) {
		switch {
		case slices.Contains(argv, "--assignee"):
			held := `[{"id":"work-200","status":"in_progress","assignee":"seat","issue_type":"epic"},
				{"id":"work-300","status":"in_progress","assignee":"seat","dependencies":[{"type":"blocks","depends_on_id":"work-400"}]}`
			if cards[0].Assignee == "seat" {
				held += `,{"id":"work-123","status":"in_progress","assignee":"seat"}`
			}
			return []byte(held + "]"), nil
		case slices.Contains(argv, "work-400"):
			return []byte(`[{"id":"work-400","status":"open"}]`), nil
		}
		return cards.run(argv)
	}
	result := dispatchResult(t, root, run, "next", "--me", "seat")
	if result.Item != cards[0].ID || cards[0].Assignee != "seat" {
		t.Fatalf("pull %+v, card %+v", result, cards[0])
	}
	_, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, run, syncSharedPR)
	})
	const want = "seat already holds work-123; not counted: work-200 (epic), work-300 (blocked by work-400)"
	if GetExitCode(err) != ExitActionRequired || err.Error() != want {
		t.Fatalf("second pull: got %v, want exit 6 and %q", err, want)
	}
}

func TestDispatchNextCountsTaskWhenBlockerLookupFails(t *testing.T) {
	root := pullTestQueue(t)
	cards := pullTestCards{{ID: "work-123", Title: "Parser", Status: "open", Labels: []string{"fleet"}}}
	run := func(argv []string) ([]byte, error) {
		switch {
		case slices.Contains(argv, "--assignee"):
			return []byte(`[{"id":"work-300","status":"in_progress","assignee":"seat","dependencies":[{"type":"blocks","depends_on_id":"work-400"}]}]`), nil
		case slices.Contains(argv, "--id") && argv[slices.Index(argv, "--id")+1] == "work-400":
			return nil, fmt.Errorf("blocker lookup failed")
		default:
			return cards.run(argv)
		}
	}
	_, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, run, syncSharedPR)
	})
	if GetExitCode(err) != ExitActionRequired || err.Error() != "seat already holds work-300" || cards[0].Assignee != "" {
		t.Fatalf("pull error = %v, cards %+v", err, cards)
	}
}
