package source

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Regression: a foreign queue contained a mailbox literally named "--session".
// Its roster entry poisoned WatchDirectories and its history argv prevented
// refresh.settle. Valid mailboxes must survive with one anonymous coverage gap.
func TestInvalidMailboxNamesAreBoundedCoverageGaps(t *testing.T) {
	for _, mode := range []string{"full", "streaming"} {
		t.Run(mode+" history", func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "session1")
			past := time.Now().UTC().Add(-time.Minute)
			const id = "2026-12-15T12-00-00.000Z_pid1_1234abcd"
			entry := thread.Entry{ID: id, Thread: "work/item", From: "alice", To: []string{"alice"}, Kind: format.KindStatus, Subject: "status", Created: past.Format(time.RFC3339Nano)}
			message := board.Message{
				Key: base + "#" + id, Namespace: base, Root: root, Session: "session1", ID: id, Thread: entry.Thread,
				Copies: []board.MessageCopy{{Root: root, Session: "session1", Agents: []string{"alice", "--session"}}},
			}
			runner := &streamMockRunner{
				listJSON:   buildListJSON(base, map[string][]board.Message{entry.Thread: {message}}),
				exportByID: map[string]thread.Entry{id: entry},
			}
			env := board.Env{Dir: base, Now: func() time.Time { return past }, Run: runner}
			var result board.Result
			var messages []board.Message
			if mode == "full" {
				result, messages, _, _ = ReadHistory(context.Background(), env, base, nil, nil)
			} else {
				var watcher WatchHistory
				var delta []board.Message
				result, delta, _, _, _ = watcher.Read(context.Background(), env, base, nil, 1, nil)
				messages = delta
			}
			if result.ReadFailed || !result.Coverage.Partial() || result.Coverage.Skipped != 1 || result.Coverage.Detail != "1 invalid mailbox name" {
				t.Fatalf("history result = %+v", result)
			}
			if len(messages) != 1 || len(messages[0].Copies) != 1 || strings.Join(messages[0].Copies[0].Agents, ",") != "alice" {
				t.Fatalf("valid history was not retained with sanitized copies: %+v", messages)
			}
			if got := strings.Join(runner.agentArgs, ";"); got != "alice" {
				t.Fatalf("history --agents argv = %q, want only the valid handle", got)
			}
			if strings.Contains(result.Coverage.Detail, "--session") || strings.Contains(result.Coverage.Detail, "/") || strings.Contains(result.Coverage.Detail, "no agents") {
				t.Fatalf("coverage gap leaked or degraded: %q", result.Coverage.Detail)
			}
			if mode == "streaming" {
				watchJSON := strings.Replace(string(buildListJSON(base, map[string][]board.Message{entry.Thread: {message}})), `"agents":["alice","--session"]`, `"agents":["--session"]`, 1)
				var second WatchHistory
				partialRunner := &streamMockRunner{listJSON: []byte(watchJSON), exportByID: map[string]thread.Entry{}}
				result, _, _, _, _ = second.Read(context.Background(), board.Env{Dir: base, Now: func() time.Time { return past }, Run: partialRunner}, base, nil, 1, nil)
				if result.ReadFailed || result.Coverage.Detail != "1 invalid mailbox name" || strings.Contains(result.Coverage.Detail, "no agents") {
					t.Fatalf("all-invalid history root degraded the partial result: %+v", result)
				}
			}
		})
	}
}

func TestEmptyHistoryRootRetainsCoverageGap(t *testing.T) {
	base := t.TempDir()
	const id = "2026-12-15T12-00-00.000Z_pid1_1234abcd"
	root := filepath.Join(base, "s")
	msg := board.Message{Key: base + "#" + id, Namespace: base, Root: root, Session: "s", Thread: "work/item", ID: id, Copies: []board.MessageCopy{{Root: root, Session: "s", Agents: []string{}}}}
	for _, mode := range []string{"full", "watch"} {
		t.Run(mode, func(t *testing.T) {
			runner := &streamMockRunner{listJSON: buildListJSON(base, map[string][]board.Message{msg.Thread: {msg}})}
			env := board.Env{Dir: base, Now: func() time.Time { return time.Unix(1800000000, 0) }, Run: runner}
			var result board.Result
			if mode == "full" {
				result, _, _, _ = ReadHistory(context.Background(), env, base, nil, nil)
			} else {
				var watcher WatchHistory
				result, _, _, _, _ = watcher.Read(context.Background(), env, base, nil, 1, nil)
			}
			if result.Status != board.StatusDegraded || !result.Coverage.Partial() || !strings.Contains(result.Coverage.Detail, "history root has no agents") || runner.exportCalls != 0 {
				t.Fatalf("empty root result = %+v, export calls = %d", result, runner.exportCalls)
			}
		})
	}
}
