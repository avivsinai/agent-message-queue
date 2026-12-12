package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Exercise the forge response, configured route and actual recipient mailbox
// together, including a rerun before the board has observed the delivery.
func TestContributorReviewFollowsThePushedHead(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	ctx := context.Background()
	_, env, err := resolveBoardSelection(ctx, f.env, boardSelection{session: "source", me: "asker"})
	if err != nil {
		t.Fatal(err)
	}
	routeFile := filepath.Join(t.TempDir(), "board.json")
	if err := os.WriteFile(routeFile, []byte(`{"forges":{"github":{"review_routes":{"demo/project":"source/worker"}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := board.LoadConfig(routeFile, "")
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	now := time.Now().UTC()
	head := strings.Repeat("a", 40)
	// Review finding: a contributor replying inline has not reviewed their own change.
	reviews := fmt.Sprintf(`[{"state":"COMMENTED","author":{"login":"Contributor"},"commit":{"oid":%q}}]`, head)
	count := 1
	plan := board.NotifyPlan{Store: f.store, Env: env, Config: cfg.Board, Session: "source", Sender: "asker", Recipients: []string{"user"}}
	for _, h := range []string{"asker", "worker", "user"} {
		plan.Roster = append(plan.Roster, board.RosterEntry{Session: "source", Handle: h, ValidHandle: true})
	}
	plan.Projected = func(_ board.Snapshot, at time.Time) board.Model {
		data := fmt.Sprintf(`{"data":{"viewer":{"login":"owner"},"r0":{"pullRequests":{"nodes":[{"number":1,"title":"Contributor change","url":"https://github.com/demo/project/pull/1","createdAt":%q,"author":{"login":"contributor"},"commits":{"nodes":[{"commit":{"oid":%q}}]},"reviews":{"totalCount":%d,"pageInfo":{"hasPreviousPage":false},"nodes":%s},"reviewRequests":{"totalCount":0}}]}}}}`, now.Add(-2*time.Hour).Format(time.RFC3339), head, count, reviews)
		result := (source.GitHub{}).Build([]byte(data), []string{"demo/project"}, at, nil)
		if len(result.Items) != 1 {
			t.Fatalf("forge read: %+v", result)
		}
		item := result.Items[0]
		item.Source = "github"
		return board.Model{GeneratedAt: at, PublishedAt: at, Generation: 1, Forge: []board.Card{{Items: []board.Item{item}}}, Stations: []board.Station{{Session: "source", Handle: "worker", State: board.StationNotMeasured, Wake: board.StationWake{Live: true}}}, Sources: []board.SourceView{{Name: "github", Status: board.StatusOK}, {Name: "amq", Status: board.StatusOK}, {Name: "beads", Status: board.StatusOK}}}
	}
	notify := func() {
		t.Helper()
		r := board.Notify(ctx, plan)
		if r.Err != nil || r.NoticeErr != nil {
			t.Fatalf("notify: %v, %v", r.Err, r.NoticeErr)
		}
	}
	notify()
	// A new board sync has not happened. Lose the post-send bookkeeping:
	// the recipient's queue must still prove which head it already received.
	if err := os.Remove(filepath.Join(f.store.Dir, "floor-notices.json")); err != nil {
		t.Fatal(err)
	}
	notify()
	old := head
	head = strings.Repeat("b", 40)
	reviews = fmt.Sprintf(`[{"state":"CHANGES_REQUESTED","author":{"login":"reviewer"},"databaseId":17,"commit":{"oid":%q}},{"state":"COMMENTED","author":{"login":"contributor"},"commit":{"oid":%q}}]`, old, head)
	count = 2
	notify()
	reviews = fmt.Sprintf(`[{"state":"APPROVED","author":{"login":"reviewer"},"commit":{"oid":%q}}]`, head)
	count = 1
	notify()
	raw, err := env.Run.Run(ctx, env.Dir, []string{"amq", "thread", "--agents", "worker", "--id", "review/demo/project/1", "--include-body", "--json"})
	if err != nil {
		t.Fatal(err)
	}
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Kind != "review_request" || entries[1].Kind != "review_request" || !strings.Contains(entries[0].Body, old) || !strings.Contains(entries[1].Body, head) || !strings.Contains(entries[1].Body, entries[0].ID) {
		t.Fatalf("delivered reviews: %+v", entries)
	}
}
