package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func setWIPProfile(t *testing.T, base, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(base, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead","wip_profile":`+value+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// publishFullReview writes board facts with two pull requests in review, which
// is the limit of the steady profile here.
func publishFullReview(t *testing.T, base string, observed time.Time) {
	t.Helper()
	merged := 28
	raw, err := json.Marshal(boardcontract.WIPFacts{
		Schema: boardcontract.WIPFactsSchema, ObservedAt: observed, LiveBuilders: 1, Merged: &merged,
		Seats:   []boardcontract.WIPSeat{{Session: "s1", Handle: "seat"}, {Handle: "seat"}},
		Reviews: []boardcontract.WIPReview{{PR: "acme/demo#1"}, {PR: "acme/demo#2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, filepath.FromSlash(boardcontract.WIPFactsPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchWIPProfileIsOptInAndFailsOpen(t *testing.T) {
	const hold = "HOLD review 2 >= max(1 live, ceil(28 merged * 0.5 / 7)) = 2 [acme/demo#1, acme/demo#2]"
	for name, row := range map[string]struct {
		profile string
		age     time.Duration
		warning string
		held    bool
	}{
		"no setting":      {profile: `""`},
		"invalid setting": {profile: `2`, warning: `dispatch.wip_profile is 2; use "steady", "aggressive" or "max"; the setting is ignored`},
		"stale facts":     {profile: `"steady"`, age: time.Hour, warning: "dispatch.wip_profile steady has no effect now: the board facts are older than 30m0s"},
		"future facts":    {profile: `"steady"`, age: -time.Hour, warning: "the board facts are from the future"},
		"fresh facts":     {profile: `"steady"`, held: true},
	} {
		t.Run(name, func(t *testing.T) {
			root := pullTestQueue(t)
			setWIPProfile(t, root, row.profile)
			publishFullReview(t, root, time.Now().Add(-row.age))
			cards := pullTestCards{{ID: "work-123", Title: "Parser", Status: "open", Labels: []string{"fleet"}}}
			_, stderr, err := captureEnvOutput(t, func() error {
				return dispatchWithTools([]string{"next", "--root", root, "--me", "seat"}, cards.run, syncSharedPR)
			})
			if row.held {
				if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), hold) || cards[0].Assignee != "" {
					t.Fatalf("want a hold, got %v", err)
				}
				return
			}
			if err != nil || cards[0].Assignee != "seat" {
				t.Fatalf("pull: %v, card %+v", err, cards[0])
			}
			if !strings.Contains(stderr, row.warning) || row.warning == "" && strings.Contains(stderr, "wip_profile") {
				t.Fatalf("stderr %q, want %q", stderr, row.warning)
			}
		})
	}
}

func TestDispatchAssignForceWIPRecordsTheReason(t *testing.T) {
	clearSendMailboxTestEnv(t)
	project := t.TempDir()
	root := sessionRoot(t, project, "s1", "seat", "lead")
	base := filepath.Dir(root)
	configureSendTestRoot(t, base, "seat", "lead")
	setWIPProfile(t, base, `"steady"`)
	publishFullReview(t, base, time.Now())
	cards := pullTestCards{{ID: "work-123", Title: "Parser", Description: "Build it.", Status: "open"}}
	run := func(argv []string) ([]byte, error) {
		if slices.Contains(argv, "--if-status") {
			cards[0].Assignee, cards[0].Status = "seat", "in_progress"
			return nil, nil
		}
		return cards.run(argv)
	}
	assign := func(extra ...string) (string, error) {
		args := append([]string{"assign", "work-123", "--root", root, "--me", "lead", "--to", "seat", "--tracker", "beads", "--json"}, extra...)
		stdout, _, err := captureEnvOutput(t, func() error { return dispatchWithTools(args, run, syncSharedPR) })
		return stdout, err
	}
	if _, err := assign(); GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "--force-wip '<reason>'") {
		t.Fatalf("a session queue did not read the base facts: %v", err)
	}
	if _, err := assign("--force-wip", " "); GetExitCode(err) != ExitUsage {
		t.Fatalf("an empty reason gave %v", err)
	}
	stdout, err := assign("--force-wip", "release blocker")
	if err != nil {
		t.Fatal(err)
	}
	var result dispatch.Result
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	opener, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "seat"), result.Opener+".md"))
	if err != nil || opener.Header.Context[boardcontract.DispatchForceWIP] != "release blocker" {
		t.Fatalf("opener %+v, err %v", opener.Header, err)
	}
}
