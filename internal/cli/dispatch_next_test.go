package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	case slices.Contains(argv, "ready") && slices.Contains(argv, "--unassigned") && slices.Contains(argv, "fleet"):
		return json.Marshal(cards)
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
