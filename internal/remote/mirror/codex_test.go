package mirror

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/remote/sessionlog"
)

// rollout is one synthetic Codex rollout event line, n seconds after base.
func rollout(n int, payload map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"timestamp": at(n), "type": "event_msg", "payload": payload})
	return string(raw)
}

func codexItem(n int, turn string, item map[string]any) string {
	return rollout(n, map[string]any{"type": "item_completed", "thread_id": "th", "turn_id": turn, "item": item})
}

func codexPrompt(n int, text string, extra map[string]any) string {
	item := map[string]any{"type": "UserMessage", "id": "u1", "content": []any{map[string]any{"type": "text", "text": text}}}
	for k, v := range extra {
		item[k] = v
	}
	return codexItem(n, "t1", item)
}

// A finished Codex turn makes one post: its prompt, its tool count and its
// last answer, never a command, its output or a file change. A turn the
// Buzz carrier sent (its client_id carried) names Buzz as its cause.
func TestFoldCodexRendersFinishedTurns(t *testing.T) {
	const clientID = "amqr1_local_codex-1_00000000-0000-4000-8000-000000000001"
	carried := func(id string) bool { return id == sessionlog.CodexCarriedID(clientID) }
	start := rollout(0, map[string]any{"type": "task_started", "turn_id": "t1", "turn_attribution": map[string]any{"turn_id": "t1", "turn_trigger": "user"}})
	turn := func(user string) []string {
		return []string{
			`{"timestamp":"` + at(0) + `","type":"session_meta","payload":{"id":"th","history_mode":"paginated","base_instructions":{"text":"SECRET"}}}`,
			start,
			user,
			codexItem(1, "t1", map[string]any{"type": "AgentMessage", "id": "a1", "phase": "commentary", "content": []any{map[string]any{"type": "Text", "text": "Running them."}}}),
			codexItem(4, "t1", map[string]any{"type": "CommandExecution", "id": "c1", "source": "agent", "command": []any{"SECRET"}, "aggregated_output": "SECRET", "status": "completed"}),
			codexItem(5, "t1", map[string]any{"type": "CommandExecution", "id": "c2", "source": "user_shell", "command": []any{"SECRET"}, "status": "completed"}),
			codexItem(6, "t1", map[string]any{"type": "FileChange", "id": "f1", "changes": map[string]any{"a.go": map[string]any{"diff": "SECRET"}}}),
			codexItem(9, "t1", map[string]any{"type": "CommandExecution", "id": "c3", "source": "agent", "command": []any{"SECRET"}, "status": "completed"}),
			codexItem(11, "t1", map[string]any{"type": "AgentMessage", "id": "a2", "phase": "final_answer", "content": []any{map[string]any{"type": "Text", "text": "All green."}}}),
			rollout(12, map[string]any{"type": "task_complete", "turn_id": "t1", "last_agent_message": "All green.", "error": nil}),
		}
	}
	const finished = "▶ run the tests\n✓ 3 tools (command ×2, edit) · 12s\nAll green."
	rows := []struct {
		name   string
		lines  []string
		events []string
		post   string
	}{{
		name:   "terminal prompt",
		lines:  turn(codexPrompt(0, "run the tests\nand fix them", nil)),
		events: []string{sessionlog.Ended},
		post:   finished,
	}, {
		name:   "Buzz prompt",
		lines:  turn(codexPrompt(0, "run the tests", map[string]any{"client_id": clientID})),
		events: []string{sessionlog.Ended},
		post:   "▶ Buzz\n✓ 3 tools (command ×2, edit) · 12s",
	}, {
		// agent-message-queue-7fz review: reasoning and subagent items after
		// the end edited the post with no new work.
		name: "items after the end that change no post",
		lines: append(turn(codexPrompt(0, "run the tests", nil)),
			codexItem(14, "t1", map[string]any{"type": "Reasoning", "id": "r1", "summary_text": []any{"x"}}),
			codexItem(15, "t1", map[string]any{"type": "SubAgentActivity", "id": "s1", "kind": "started"}),
			codexItem(16, "t1", map[string]any{"type": "UserMessage", "id": "u2", "content": []any{map[string]any{"type": "text", "text": "later"}}})),
		events: []string{sessionlog.Ended},
		post:   finished,
	}, {
		// agent-message-queue-7fz review: a turn that failed before any work
		// made no post.
		name:   "error before any work",
		lines:  []string{start, codexPrompt(0, "hi", nil), rollout(2, map[string]any{"type": "task_complete", "turn_id": "t1", "last_agent_message": nil, "error": map[string]any{"message": "SECRET"}})},
		events: []string{sessionlog.Ended},
		post:   "▶ hi\n✗ error · 2s",
	}}
	// The doorbell changed its text; a rollout from an older hook holds the
	// earlier line.
	for _, doorbell := range []string{harness.Doorbell, harness.LegacyDoorbell} {
		rows = append(rows, struct {
			name   string
			lines  []string
			events []string
			post   string
		}{"doorbell prompt " + doorbell, turn(codexPrompt(0, doorbell, nil)), []string{sessionlog.Ended}, "▶ AMQ message\n✓ 3 tools (command ×2, edit) · 12s\nAll green."})
	}
	src := sessionlog.SourceFor("codex")
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var st sessionlog.State
			var kinds []string
			post := ""
			for _, l := range row.lines {
				var evs []sessionlog.Event
				st, evs = src.Fold(st, l, carried)
				for _, ev := range evs {
					kinds = append(kinds, ev.Kind)
					post = Render(ev.Turn)
				}
			}
			if !slices.Equal(kinds, row.events) {
				t.Fatalf("events = %q, want %q", kinds, row.events)
			}
			if post != row.post || strings.Contains(post, "SECRET") {
				t.Fatalf("post =\n%s\nwant\n%s", post, row.post)
			}
		})
	}
}
