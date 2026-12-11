package board

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func TestModelTaskCostAllocationScalesWithTasks(t *testing.T) {
	fixture := func(t *testing.T, n int) (Snapshot, time.Time, time.Time) {
		state, created := modelHistoryFixture(t)
		root := filepath.Join(state.BaseRoot, "alpha")
		add := func(id, from, kind string, at time.Time, context map[string]any, to string) {
			key := state.BaseRoot + "#" + id
			state.Messages[key] = Message{Namespace: "models", Key: key, Root: root, Session: "alpha", ID: id,
				From: from, To: []string{to}, Kind: kind, Created: at.Format(time.RFC3339Nano), Context: context,
				Copies: []MessageCopy{{Root: root, Session: "alpha"}}, EvidenceHash: id, Body: "x"}
		}
		start := created.Add(time.Minute)
		rows := map[usage.SessionRef][]edge.HistoryLine{}
		one := 0.01
		for i := 0; i < n; i++ {
			task := "t-scale-" + strconv.Itoa(i)
			at := start.Add(time.Duration(i*3) * time.Second)
			add(task+"-a", "alpha-lead", "status", at, map[string]any{"event": "assigned", "task": task}, "alpha-1")
			add(task+"-d", "alpha-1", "handoff", at.Add(time.Second), map[string]any{"event": "delivered", "task": task, "sha": strings.Repeat("a", 40), "size": "S"}, "alpha-lead")
			add(task+"-r", "alpha-lead", "review_response", at.Add(2*time.Second), map[string]any{"event": "reviewed", "task": task, "verdict": "pass", "round": 1, "false_done": false, "findings": []any{}}, "alpha-1")
			ref := usage.SessionRef{Harness: "native-harness", ID: "native-worker"}
			rows[ref] = append(rows[ref], edge.HistoryLine{Session: ref.ID, At: at.Add(500 * time.Millisecond), Counts: edge.HistoryCounts{Cost: &one}})
		}
		state.Input.Results[0].Result.AMQ.Conversations = append(state.Input.Results[0].Result.AMQ.Conversations,
			Conversation{Session: "alpha", Handle: "alpha-1", Provider: "native-harness", ID: "native-worker", State: "ready"},
			Conversation{Session: "alpha", Handle: "alpha-lead", Provider: "native-harness", ID: "native-lead", State: "ready"})
		return state.WithModelCostHistory(rows, false), start, start.Add(time.Duration(n*3+10) * time.Second)
	}
	small, smallSince, smallUntil := fixture(t, 20)
	large, largeSince, largeUntil := fixture(t, 200)
	smallAllocs := testing.AllocsPerRun(1, func() { _, _ = small.ModelHistory(smallSince, smallUntil) })
	largeAllocs := testing.AllocsPerRun(1, func() { _, _ = large.ModelHistory(largeSince, largeUntil) })
	if largeAllocs > smallAllocs*25 {
		t.Fatalf("cost indexing rescaled per task: 20 tasks=%v allocations, 200 tasks=%v", smallAllocs, largeAllocs)
	}
}
