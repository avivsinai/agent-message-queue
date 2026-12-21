package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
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

func TestImportedWithdrawnOrderIsNotPruneEligible(t *testing.T) {
	record := instruction.ImportRecord{Kind: instruction.ImportKindStandingOrder, LegacyID: "S7", Number: 7}
	orderID := instruction.CanonicalImportID("example", record, "record", "2026-01-01T00:00:00Z")
	withdrawalID, err := format.NewMessageID(time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	provenance := map[string]any{instruction.StandingOrderImportContext: map[string]any{
		"source": "example", "bundle_digest": instruction.Digest("first importing bundle"),
	}}
	order := Message{Namespace: "base", Key: "base#" + orderID, ID: orderID,
		From: "user", Kind: "decision", Labels: []string{StandingOrderLabel}, Context: provenance}
	withdrawal := Message{Namespace: "base", Key: "base#" + withdrawalID, ID: withdrawalID,
		From: "user", Kind: "decision", Labels: []string{WithdrawOrderLabel}, Refs: []string{order.ID}}
	state := Snapshot{Messages: map[string]Message{order.Key: order, withdrawal.Key: withdrawal}}
	// Review finding: board prune deleted a withdrawn imported order and blocked every later import at alias reservation.
	heldMessages := state.heldMessages()
	if !heldMessages[order.Key] {
		t.Fatal("full snapshot made an imported order prune-eligible")
	}
	if !heldMessages[withdrawal.Key] {
		t.Fatal("full snapshot made the withdrawal of an imported order prune-eligible")
	}
	history := newMockWatchHistory(state.Messages, nil)
	heldMessagesWithHistory, err := state.heldMessagesWithHistory(t.Context(), history)
	if err != nil {
		t.Fatal(err)
	}
	if !heldMessagesWithHistory[order.Key] {
		t.Fatal("watch history made an imported order prune-eligible")
	}
	if !heldMessagesWithHistory[withdrawal.Key] {
		t.Fatal("watch history made the withdrawal of an imported order prune-eligible")
	}
}
