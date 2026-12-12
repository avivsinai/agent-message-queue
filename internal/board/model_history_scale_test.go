package board

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func modelHistoryScaleFixture(t *testing.T, n int) (Snapshot, time.Time, time.Time) {
	t.Helper()
	state, created := modelHistoryFixture(t)
	root := filepath.Join(state.BaseRoot, "alpha")
	add := func(id, from, kind string, at time.Time, ctx map[string]any, to string) {
		key := state.BaseRoot + "#" + id
		state.Messages[key] = Message{Namespace: "models", Key: key, Root: root, Session: "alpha", ID: id,
			From: from, To: []string{to}, Kind: kind, Created: at.Format(time.RFC3339Nano), Context: ctx,
			Copies: []MessageCopy{{Root: root, Session: "alpha"}}, EvidenceHash: id, Body: "x"}
	}
	start := created.Add(time.Minute)
	for i := 0; i < n; i++ {
		task := fmt.Sprintf("t-perf-%05d", i)
		at := start.Add(time.Duration(i*3) * time.Second)
		add(task+"-a", "alpha-lead", "status", at, map[string]any{"event": "assigned", "task": task}, "alpha-1")
		add(task+"-d", "alpha-1", "handoff", at.Add(time.Second), map[string]any{"event": "delivered", "task": task, "sha": strings.Repeat("a", 40), "size": "S"}, "alpha-lead")
		add(task+"-r", "alpha-lead", "review_response", at.Add(2*time.Second), map[string]any{"event": "reviewed", "task": task, "verdict": "pass", "round": 1, "false_done": false, "findings": []any{}}, "alpha-1")
	}
	state.Input.Results[0].Result.AMQ.Conversations = append(state.Input.Results[0].Result.AMQ.Conversations,
		Conversation{Session: "alpha", Handle: "alpha-1", Provider: "native-harness", ID: "nw", State: "ready"},
		Conversation{Session: "alpha", Handle: "alpha-lead", Provider: "native-harness", ID: "nl", State: "ready"})
	return state, start, start.Add(time.Duration(n*3+10) * time.Second)
}

func measureModelHistory(t *testing.T, n int) time.Duration {
	t.Helper()
	state, since, until := modelHistoryScaleFixture(t, n)
	var best time.Duration
	for run := 0; run < 3; run++ {
		start := time.Now()
		history, err := state.ModelHistory(since, until)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		if len(history.Tasks) != n {
			t.Fatalf("ModelHistory tasks = %d, want %d", len(history.Tasks), n)
		}
		if run == 0 || elapsed < best {
			best = elapsed
		}
	}
	return best
}

// ModelHistory used to reread team records and rebuild seat indexes for every
// event. Keep the absolute bound for slow first builds and a ratio bound that
// rejects quadratic event or observation processing.
func TestModelHistoryScaleStaysBounded(t *testing.T) {
	small := measureModelHistory(t, 1000)
	large := measureModelHistory(t, 10000)
	t.Logf("1k best=%s; 10k best=%s", small, large)
	if small > 5*time.Second || large > 5*time.Second {
		t.Fatalf("ModelHistory exceeded 5s: 1k=%s 10k=%s", small, large)
	}
	if ratio := float64(large) / float64(small); ratio >= 30 {
		t.Fatalf("ModelHistory time grew %.1fx for 10x tasks, want less than 30x", ratio)
	}
}
