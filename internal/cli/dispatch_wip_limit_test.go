package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type wipTestCard struct {
	ID           string              `json:"id"`
	Status       string              `json:"status"`
	Assignee     string              `json:"assignee"`
	IssueType    string              `json:"issue_type"`
	Dependencies []map[string]string `json:"dependencies,omitempty"`
}

type wipTestCards []*wipTestCard

func (cards wipTestCards) run(argv []string) ([]byte, error) {
	value := func(flag string) string {
		if at := slices.Index(argv, flag); at >= 0 {
			return argv[at+1]
		}
		return ""
	}
	switch {
	case slices.Contains(argv, "where"):
		return []byte(`{"path":".beads"}`), nil
	case slices.Contains(argv, "list"):
		rows := []*wipTestCard{}
		ids := strings.Split(value("--id"), ",")
		for _, c := range cards {
			if slices.Contains(ids, c.ID) || value("--assignee") != "" && c.Assignee == value("--assignee") && c.Status == value("--status") {
				rows = append(rows, c)
			}
		}
		return json.Marshal(rows)
	case argv[1] == "update":
		for _, c := range cards {
			if c.ID == argv[2] {
				c.Assignee, c.Status = value("--assignee"), value("--status")
				return nil, nil
			}
		}
	}
	return nil, fmt.Errorf("unexpected Beads command %v", argv)
}

func TestDispatchWIPLimit(t *testing.T) {
	held := func(id, issueType string) *wipTestCard {
		return &wipTestCard{ID: id, Status: "in_progress", Assignee: "coder", IssueType: issueType}
	}
	var ten []*wipTestCard
	for n := range 10 {
		ten = append(ten, held(fmt.Sprintf("work-a%d", n), "task"))
	}
	blocked := held("work-blocked", "task")
	blocked.Dependencies = []map[string]string{{"depends_on_id": "work-open", "type": "blocks"}}
	for _, tc := range []struct {
		name, limit string
		held        []*wipTestCard
		refusal     string
	}{
		{name: "at the limit", limit: `,"wip_limit":10`, held: ten, refusal: "work-a0, work-a1, work-a2, work-a3, work-a4, work-a5, work-a6, work-a7, +2 more;"},
		{name: "epic and blocked task", limit: `,"wip_limit":1`, held: []*wipTestCard{held("work-epic", "epic"), blocked}},
		{name: "no setting", held: ten},
	} {
		for _, action := range []string{"assign", "move"} {
			t.Run(tc.name+"/"+action, func(t *testing.T) {
				root := initializedSendMailboxRoot(t, "lead", "coder", "other")
				if err := os.WriteFile(filepath.Join(root, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead"`+tc.limit+`}}`), 0600); err != nil {
					t.Fatal(err)
				}
				card := &wipTestCard{ID: "work-b", Status: "open", IssueType: "task"}
				cards := append(wipTestCards{card, {ID: "work-open", Status: "open"}}, tc.held...)
				args := []string{"assign", "work-b", "--to", "coder", "--body", "Build."}
				if action == "move" {
					dispatchResult(t, root, cards.run, "assign", "work-b", "--to", "other", "--body", "Build.", "--me", "lead", "--tracker", "beads")
					args = []string{"move", "work-b", "--to", "coder", "--reason", "Rebalance"}
				}
				before := *card
				args = append(args, "--me", "lead", "--tracker", "beads", "--root", root)
				assign := func() error {
					_, _, err := captureEnvOutput(t, func() error { return dispatchWithTools(args, cards.run, syncSharedPR) })
					return err
				}
				err := assign()
				mail, readErr := os.ReadDir(fsq.AgentInboxNew(root, "coder"))
				if readErr != nil {
					t.Fatal(readErr)
				}
				if tc.refusal != "" {
					if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), tc.refusal) || len(mail) != 0 || card.Assignee != before.Assignee || card.Status != before.Status {
						t.Fatalf("err %v, mail %d, card %+v", err, len(mail), card)
					}
					return
				}
				if err != nil || len(mail) != 1 || card.Assignee != "coder" {
					t.Fatalf("err %v, mail %d, card %+v", err, len(mail), card)
				}
				// The agent now holds work-b. A repeat adds no work, so it passes.
				if err := assign(); err != nil {
					t.Fatalf("repeat: %v", err)
				}
			})
		}
	}
}
