package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func TestImportedHistoryIsReadOnlyAndCreatesNoBoardNotices(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	imported := &instruction.ImportedLifecycle{Source: "example:source-1", ImportedAt: now.Format(time.RFC3339Nano)}
	row := OwnerInstruction{ID: "import-1", Type: instruction.TypeInstruction, State: instruction.StateOpen,
		Created: now.Add(-48 * time.Hour).Format(time.RFC3339Nano), Imported: imported, Words: "historical words",
		Promises: []instruction.Promise{{Number: 1, State: instruction.PromiseStateOpen, Due: now.Add(-time.Hour).Format(time.RFC3339Nano)}}}
	page := buildInstructionPage(Model{GeneratedAt: now, InstructionsRead: true, Instructions: []OwnerInstruction{row}})
	if len(page.Rows) != 1 || page.Rows[0].CanAct || page.Rows[0].CanAccept || page.Rows[0].CanAgain ||
		len(page.Rows[0].PromiseRows) != 1 || page.Rows[0].PromiseRows[0].Overdue {
		t.Fatalf("imported instruction page = %#v", page.Rows)
	}
	model := Model{GeneratedAt: now, InstructionsRead: true, Instructions: []OwnerInstruction{row}}
	if problems := ownerInstructionProblems(model, now); len(problems) != 0 {
		t.Fatalf("imported history created instruction notices: %#v", problems)
	}
	if problems := promiseProblems(model, now); len(problems) != 0 {
		t.Fatalf("imported history created promise notices: %#v", problems)
	}
}

func TestImportedStatusNeverEntersRequests(t *testing.T) {
	message := requestMessage("import-status", "status", "owner-instructions", "user", []string{"user"}, "", requestNow)
	message.Context = map[string]any{instruction.ImportContext: map[string]any{"schema": float64(1)}}
	view := requestSnapshot(message).RequestView(requestNow)
	if len(view.Recent) != 0 || len(view.Older) != 0 || len(view.Undated) != 0 {
		t.Fatalf("imported status entered Requests: %#v", view)
	}
}

func TestImportedHistoryRetainedForBoardRefresh(t *testing.T) {
	message := Message{Kind: "status", Context: map[string]any{instruction.ImportContext: map[string]any{"schema": float64(1)}}}
	if !hasInstructionLifecycle(message) {
		t.Fatal("import-only message does not trigger instruction evidence refresh")
	}
}
