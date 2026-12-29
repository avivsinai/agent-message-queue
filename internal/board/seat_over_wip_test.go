package board

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCheckReportsSeatOverWIPLimitOnce(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	check := func(tasks, limit int) []Problem {
		t.Helper()
		snap := Snapshot{Schema: SnapshotSchema, BaseRoot: "/work/.agent-mail", Generation: 1, PublishedAt: now, Tasks: map[string]Task{}}
		snap.Input = Input{Known: map[string]string{}, Config: DefaultConfig(), Now: now, Results: []NamedResult{
			{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, Namespace: "/tmp/beads.db"}},
			{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now,
				AMQ: &AMQContext{BaseRoot: "/work/.agent-mail", Sessions: []SessionInfo{{Name: "s1"}}},
				Roster: []RosterEntry{{Session: "s1", Handle: "coder", ValidHandle: true, Counted: true, PresenceSource: "notifier_live",
					LastReadAt: now.Add(-time.Minute)}}}},
		}}
		add := func(id, issueType string, state State) {
			fact := Item{Source: "beads", Namespace: "/tmp/beads.db", Ref: Ref{Kind: RefBead, ID: id}, Title: id, State: state,
				Owner: Owner{Kind: OwnerAgent, Handle: "coder"}, UpdatedAt: now,
				Evidence: []Evidence{{Field: "status", Value: "in_progress"}, {Field: "issue_type", Value: issueType}}}
			snap.Input.Known[id] = "in_progress"
			snap.Tasks["bead:"+id] = Task{ID: "bead:" + id, Title: id, Authority: "beads:" + id, Aliases: []string{"beads:" + id}, Fact: fact, ObservedAt: now}
		}
		for n := range tasks {
			add(fmt.Sprintf("demo-t%d", n), "task", StateActive)
		}
		add("demo-epic", "epic", StateActive)
		add("demo-blocked", "task", StateBlocked)
		cfg := DefaultConfig()
		cfg.WIPLimit = limit
		problems, err := Check(snap.ProjectCheck(cfg, now, Freshness{}), cfg, now)
		if err != nil {
			t.Fatal(err)
		}
		return problems
	}
	if problems := check(2, 0); len(problems) != 0 {
		t.Fatalf("no limit: %+v", problems)
	}
	if problems := check(2, 2); len(problems) != 0 {
		t.Fatalf("an epic or a blocked task counted: %+v", problems)
	}
	for _, tasks := range []int{3, 4} {
		problems := check(tasks, 2)
		if len(problems) != 1 || problems[0].Incident() != `["seat_over_wip","s1","coder"]` || !strings.Contains(problems[0].Text, fmt.Sprintf("holds %d tasks", tasks)) {
			t.Fatalf("%d tasks: %+v", tasks, problems)
		}
	}
}
