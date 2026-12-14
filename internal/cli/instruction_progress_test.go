package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// W12 D1: a dispatch todo references the order; its assignee's status resets the clock.
func TestInstructionProgressUsesReferencedDispatchFlow(t *testing.T) {
	t.Setenv(envClaudeSession, "")
	t.Setenv("CLAUDE_CODE_HOST_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	setOptionalEnv(t, envMe, "", false)
	root := t.TempDir()
	_, _ = captureOutput(t, func() error {
		return runInit([]string{"--root", root, "--agents", "user,lead,coder,lead2"})
	})
	promote := func(id string) instructionCLIResult {
		t.Helper()
		writeInstructionCLICapture(t, root, id, "work on "+id+"\n", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
		stdout, stderr := captureOutput(t, func() error {
			return runInstruction([]string{"promote", "--me", "user", "--root", root, "--assignee", "coder", id, "--json"})
		})
		if stderr != "" {
			t.Fatalf("promote %s stderr = %q", id, stderr)
		}
		var result instructionCLIResult
		if err := json.Unmarshal([]byte(stdout), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	linked := promote("linked-order")
	unlinked := promote("unlinked-order")
	otherRecipient := promote("other-recipient-order")

	send := func(from, to, refs string) string {
		t.Helper()
		args := []string{"--root", root, "--me", from, "--kind", "todo", "--body", "dispatch order", "--json"}
		if from != "lead" {
			args = []string{"--root", root, "--me", from, "--kind", "status", "--body", "progress", "--json"}
		}
		if refs != "" {
			args = append(args, "--refs", refs)
		}
		args = append(args, "--to", to)
		if to == "coder,lead2" {
			args = append(args, "--thread", "owner-instructions")
		}
		stdout, stderr := captureOutput(t, func() error { return runSend(args) })
		if stderr != "" {
			t.Fatalf("send from %s stderr = %q", from, stderr)
		}
		var result struct{ ID string }
		if err := json.Unmarshal([]byte(stdout), &result); err != nil {
			t.Fatal(err)
		}
		return result.ID
	}
	linkedTodo := send("lead", "coder", linked.Record.MessageID)
	linkedStatus := send("coder", "lead", linkedTodo)
	plainTodo := send("lead", "coder", "")
	plainStatus := send("coder", "lead", plainTodo)
	otherTodo := send("lead", "coder,lead2", otherRecipient.Record.MessageID)
	otherStatus := send("lead2", "lead", otherTodo)

	messages := map[string]board.Message{}
	for _, stored := range []struct {
		handle string
		id     string
		inbox  bool
	}{
		{handle: "coder", id: linkedTodo, inbox: true},
		{handle: "lead", id: linkedStatus, inbox: true},
		{handle: "coder", id: plainTodo, inbox: true},
		{handle: "lead", id: plainStatus, inbox: true},
		{handle: "coder", id: otherTodo, inbox: true},
		{handle: "lead", id: otherStatus, inbox: true},
	} {
		path := filepath.Join(fsq.AgentOutboxSent(root, stored.handle), stored.id+".md")
		if stored.inbox {
			path = filepath.Join(fsq.AgentInboxNew(root, stored.handle), stored.id+".md")
		}
		message, err := format.ReadMessageFile(path)
		if err != nil {
			t.Fatal(err)
		}
		key := root + "#" + message.Header.ID
		messages[key] = board.Message{Namespace: root, Root: root, Key: key, ID: message.Header.ID,
			Copies: []board.MessageCopy{{Root: root, Agents: append([]string{message.Header.From}, message.Header.To...)}},
			Thread: message.Header.Thread, From: message.Header.From, To: message.Header.To,
			Kind: message.Header.Kind, Refs: message.Header.Refs, Created: message.Header.Created, Body: message.Body}
	}
	now := time.Now().UTC()
	snapshot := board.Snapshot{Generation: 1, PublishedAt: now, BaseRoot: root, Messages: messages,
		Input: board.Input{Dir: "/work", Results: []board.NamedResult{
			{Name: "amq", Result: board.Result{Status: board.StatusOK, AMQ: &board.AMQContext{Project: "proj"}}},
			{Name: "amq-history", Result: board.Result{Status: board.StatusOK}},
		}},
		Tasks: map[string]board.Task{}, Facts: map[string]board.AliasFact{}, Dismissed: map[string]bool{}, ActionCancelled: map[string]bool{}}
	for _, result := range []instructionCLIResult{linked, unlinked, otherRecipient} {
		snapshot.Input.Results[0].Result.Instructions = append(snapshot.Input.Results[0].Result.Instructions, board.OwnerInstruction{
			ID: result.Record.MessageID, Type: result.Lifecycle.Type, State: result.Lifecycle.State,
			Created: result.Record.Created, PromotionID: result.Lifecycle.PromotionID, CurrentID: result.Lifecycle.CurrentID,
			PromotedAt: now.Add(-30 * time.Hour).Format(time.RFC3339), Assignee: result.Lifecycle.Assignee, Words: result.Record.Words,
		})
	}
	snapshot.Input.Results[0].Result.InstructionsRead = true
	models := map[string]board.Model{
		"Project":          snapshot.Project(board.DefaultConfig(), now, "test"),
		"ProjectCheck":     snapshot.ProjectCheck(board.DefaultConfig(), now, board.Freshness{}),
		"ProjectCheckWith": snapshot.ProjectCheckWith(board.DefaultConfig(), now, board.Freshness{}, nil),
	}
	for name, model := range models {
		problems, err := board.Check(model, board.DefaultConfig(), now)
		if err != nil {
			t.Fatal(err)
		}
		var overdue []string
		for _, problem := range problems {
			if problem.Kind == board.ProblemInstructionOverdue {
				overdue = append(overdue, problem.Request)
			}
		}
		if len(overdue) != 2 || overdue[0] != unlinked.Record.MessageID || overdue[1] != otherRecipient.Record.MessageID {
			t.Fatalf("%s overdue = %v, want unlinked and other-recipient orders; instructions=%+v", name, overdue, model.Instructions)
		}
		if model.Instructions[0].ProgressAt == "" || model.Instructions[1].ProgressAt != "" || model.Instructions[2].ProgressAt != "" {
			t.Fatalf("%s progress = %q, %q, %q; want linked only", name,
				model.Instructions[0].ProgressAt, model.Instructions[1].ProgressAt, model.Instructions[2].ProgressAt)
		}
	}
	if _, err := os.Stat(filepath.Join(fsq.AgentInboxNew(root, "coder"), linkedTodo+".md")); err != nil {
		t.Fatal(err)
	}
}
