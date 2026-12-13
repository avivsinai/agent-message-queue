package board

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const ownerInstructionOverdueAfter = 24 * time.Hour

// OwnerInstruction is the public, read-only lifecycle of one promoted owner record.
type OwnerInstruction struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	State       string `json:"state"`
	Created     string `json:"created"`
	PromotionID string `json:"promotion_id,omitempty"`
	CurrentID   string `json:"current_id,omitempty"`
	PromotedAt  string `json:"promoted_at,omitempty"`
	Assignee    string `json:"assignee,omitempty"`
	Words       string `json:"words,omitempty"`
	Reason      string `json:"reason,omitempty"`
	ErrorCode   string `json:"error_code,omitempty"`
	Overdue     bool   `json:"overdue"`
}

func ownerInstructionAge(instruction OwnerInstruction, now time.Time) (time.Duration, bool) {
	created, err := time.Parse(time.RFC3339Nano, instruction.Created)
	if err != nil {
		return 0, false
	}
	return now.Sub(created), true
}

// ownerInstructionClock starts at promotion. A newer scoped status from the
// assignee on a dispatch request referencing the instruction resets it.
func ownerInstructionClock(m Model, instruction OwnerInstruction) (time.Time, string) {
	clock, err := time.Parse(time.RFC3339Nano, instruction.PromotedAt)
	if err != nil {
		return time.Time{}, "promotion time unavailable"
	}
	basis := "promotion time (no newer assignee progress in referenced requests)"
	for _, requests := range [][]Request{m.Requests.Recent, m.Requests.Older, m.Requests.Undated} {
		for _, request := range requests {
			if !slices.Contains(request.Message.Refs, instruction.ID) && !slices.Contains(request.Message.Refs, instruction.PromotionID) {
				continue
			}
			for _, recipient := range request.Recipients {
				progress := recipient.LatestProgress
				if !recipient.Scoped || recipient.Handle != instruction.Assignee || progress == nil || !progress.Created.After(clock) {
					continue
				}
				clock = progress.Created
				basis = "latest assignee progress at " + clock.UTC().Format(time.RFC3339Nano)
			}
		}
	}
	return clock, basis
}

func ownerInstructionIsOverdue(m Model, instruction OwnerInstruction, now time.Time) bool {
	if instruction.State != "open" || instruction.Type == "standing_order" || instruction.PromotionID == "" || instruction.ErrorCode != "" {
		return false
	}
	clock, _ := ownerInstructionClock(m, instruction)
	return !clock.IsZero() && now.Sub(clock) >= ownerInstructionOverdueAfter
}

func cleanInstructionWords(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && isDisplayControl(r) {
			return '�'
		}
		return r
	}, s)
}

type instructionPageRow struct {
	OwnerInstruction
	Title string
	Age   string
	Clock string
}

type instructionViewPage struct {
	Read bool
	Rows []instructionPageRow
}

func buildInstructionPage(m Model) instructionViewPage {
	page := instructionViewPage{Read: m.InstructionsRead, Rows: []instructionPageRow{}}
	if !m.InstructionsRead {
		return page
	}
	for _, instruction := range m.Instructions {
		display := instruction
		display.ID = clean(display.ID)
		display.Type = clean(display.Type)
		display.State = clean(display.State)
		display.Created = clean(display.Created)
		display.Assignee = clean(display.Assignee)
		display.Reason = clean(display.Reason)
		display.ErrorCode = clean(display.ErrorCode)
		display.Words = cleanInstructionWords(display.Words)
		display.Overdue = ownerInstructionIsOverdue(m, instruction, m.GeneratedAt)
		row := instructionPageRow{OwnerInstruction: display, Title: cleanTitle(clean(firstLine(instruction.Words)))}
		if row.Title == "" {
			row.Title = display.ID
		}
		if elapsed, ok := ownerInstructionAge(instruction, m.GeneratedAt); ok {
			if elapsed < 0 {
				elapsed = 0
			}
			row.Age = age(elapsed) + " ago"
		} else {
			row.Age = "creation time unknown"
		}
		if instruction.State == "open" && instruction.Type != "standing_order" && instruction.PromotionID != "" {
			_, basis := ownerInstructionClock(m, instruction)
			row.Clock = "Overdue clock: " + basis
		}
		page.Rows = append(page.Rows, row)
	}
	return page
}

func writeInstructions(b *strings.Builder, m Model) {
	if !m.InstructionsRead {
		b.WriteString("Owner instructions not read.\n")
		return
	}
	fmt.Fprintf(b, "Owner instructions (%d open promoted)\n", len(m.Instructions))
	for _, instruction := range m.Instructions {
		fmt.Fprintf(b, "\n%s [%s/%s]", clean(instruction.ID), clean(instruction.Type), clean(instruction.State))
		if ownerInstructionIsOverdue(m, instruction, m.GeneratedAt) {
			b.WriteString(" [overdue]")
		}
		if instruction.Assignee != "" {
			fmt.Fprintf(b, " assignee=%s", clean(instruction.Assignee))
		}
		if instruction.Created != "" {
			fmt.Fprintf(b, " created=%s", clean(instruction.Created))
		}
		b.WriteString("\n")
		if instruction.State == "open" && instruction.Type != "standing_order" && instruction.PromotionID != "" {
			_, basis := ownerInstructionClock(m, instruction)
			fmt.Fprintf(b, "  overdue clock: %s\n", basis)
		}
		if instruction.ErrorCode != "" {
			fmt.Fprintf(b, "  history error: %s\n", clean(instruction.ErrorCode))
		}
		if words := cleanInstructionWords(firstLine(instruction.Words)); words != "" {
			fmt.Fprintf(b, "  %s\n", words)
		}
		if instruction.Reason != "" {
			fmt.Fprintf(b, "  reason: %s\n", clean(firstLine(instruction.Reason)))
		}
	}
}

func ownerInstructionProblems(m Model, now time.Time) []Problem {
	var problems []Problem
	for _, instruction := range m.Instructions {
		if !ownerInstructionIsOverdue(m, instruction, now) {
			continue
		}
		clock, _ := ownerInstructionClock(m, instruction)
		problem := Problem{
			Kind:    ProblemInstructionOverdue,
			Request: instruction.ID,
			Handle:  instruction.Assignee,
			Text: fmt.Sprintf("Owner instruction %s has had no progress for %s: %s",
				clean(instruction.ID), now.Sub(clock).Round(time.Second), cleanInstructionWords(firstLine(instruction.Words))),
		}
		problems = append(problems, problem)
	}
	return problems
}
