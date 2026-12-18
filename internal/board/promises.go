package board

import (
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

type instructionPromiseRow struct {
	Number      int
	Text        string
	Trigger     string
	State       string
	Due         string
	Overdue     bool
	History     []instruction.PromiseRedate
	ClosedAt    string
	CloseReason string
}

func promiseIsOverdue(promise instruction.Promise, now time.Time) bool {
	if promise.State != instruction.PromiseStateOpen {
		return false
	}
	due, err := time.Parse(time.RFC3339Nano, promise.Due)
	return err == nil && !now.Before(due)
}

func instructionPromiseRows(owner OwnerInstruction, now time.Time) []instructionPromiseRow {
	rows := make([]instructionPromiseRow, 0, len(owner.Promises))
	for _, promise := range owner.Promises {
		history := append([]instruction.PromiseRedate(nil), promise.History...)
		for i := range history {
			history[i].Reason = cleanInstructionWords(history[i].Reason)
			history[i].EscalationID = clean(history[i].EscalationID)
		}
		rows = append(rows, instructionPromiseRow{Number: promise.Number, Text: cleanInstructionWords(promise.Text),
			Trigger: cleanInstructionWords(promise.Trigger), State: clean(promise.State), Due: clean(promise.Due),
			Overdue: owner.PromotionID != "" && owner.Imported == nil && owner.State == "open" && promiseIsOverdue(promise, now), History: history, ClosedAt: clean(promise.ClosedAt),
			CloseReason: cleanInstructionWords(promise.CloseReason)})
	}
	return rows
}

func promiseProblems(m Model, now time.Time) []Problem {
	var problems []Problem
	for _, instructionRow := range m.Instructions {
		if instructionRow.State != "open" || instructionRow.PromotionID == "" || instructionRow.ErrorCode != "" {
			continue
		}
		for _, promise := range instructionRow.Promises {
			if !promiseIsOverdue(promise, now) {
				continue
			}
			identity := fmt.Sprintf("%s#%d", instructionRow.ID, promise.Number)
			problems = append(problems, Problem{Kind: ProblemPromiseOverdue, Request: identity, CardID: promise.Due,
				Handle: instructionRow.Assignee, Text: fmt.Sprintf("PROMISE OVERDUE %s due %s", identity, promise.Due)})
		}
	}
	return problems
}
