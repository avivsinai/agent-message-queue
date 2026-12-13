package board

import (
	"fmt"
	"strings"
	"time"
)

const ownerInstructionOverdueAfter = 24 * time.Hour

// OwnerInstruction is the public, read-only lifecycle of one promoted owner record.
type OwnerInstruction struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	State     string `json:"state"`
	Created   string `json:"created"`
	Assignee  string `json:"assignee,omitempty"`
	Words     string `json:"words,omitempty"`
	Reason    string `json:"reason,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
	Overdue   bool   `json:"overdue"`
}

func ownerInstructionAge(instruction OwnerInstruction, now time.Time) (time.Duration, bool) {
	created, err := time.Parse(time.RFC3339Nano, instruction.Created)
	if err != nil {
		return 0, false
	}
	return now.Sub(created), true
}

func ownerInstructionIsOverdue(instruction OwnerInstruction, now time.Time) bool {
	age, ok := ownerInstructionAge(instruction, now)
	return instruction.State == "open" && instruction.ErrorCode == "" && ok && age >= ownerInstructionOverdueAfter
}

type instructionPageRow struct {
	OwnerInstruction
	Title string
	Age   string
}

func buildInstructionPage(m Model) []instructionPageRow {
	rows := make([]instructionPageRow, 0, len(m.Instructions))
	for _, instruction := range m.Instructions {
		row := instructionPageRow{OwnerInstruction: instruction, Title: firstLine(instruction.Words)}
		if row.Title == "" {
			row.Title = instruction.ID
		}
		if elapsed, ok := ownerInstructionAge(instruction, m.GeneratedAt); ok {
			if elapsed < 0 {
				elapsed = 0
			}
			row.Age = age(elapsed) + " ago"
		} else {
			row.Age = "creation time unknown"
		}
		rows = append(rows, row)
	}
	return rows
}

func writeInstructions(b *strings.Builder, m Model) {
	fmt.Fprintf(b, "Owner instructions (%d promoted)\n", len(m.Instructions))
	for _, instruction := range m.Instructions {
		fmt.Fprintf(b, "\n%s [%s/%s]", instruction.ID, instruction.Type, instruction.State)
		if instruction.Overdue {
			b.WriteString(" [overdue]")
		}
		if instruction.Assignee != "" {
			fmt.Fprintf(b, " assignee=%s", instruction.Assignee)
		}
		if instruction.Created != "" {
			fmt.Fprintf(b, " created=%s", instruction.Created)
		}
		b.WriteString("\n")
		if instruction.ErrorCode != "" {
			fmt.Fprintf(b, "  history error: %s\n", instruction.ErrorCode)
		}
		if words := firstLine(instruction.Words); words != "" {
			fmt.Fprintf(b, "  %s\n", words)
		}
		if instruction.Reason != "" {
			fmt.Fprintf(b, "  reason: %s\n", firstLine(instruction.Reason))
		}
	}
}

func ownerInstructionProblems(m Model, now time.Time) []Problem {
	var problems []Problem
	for _, instruction := range m.Instructions {
		if !ownerInstructionIsOverdue(instruction, now) {
			continue
		}
		age, _ := ownerInstructionAge(instruction, now)
		problem := Problem{
			Kind:    ProblemInstructionOverdue,
			Request: instruction.ID,
			Handle:  instruction.Assignee,
			Text: fmt.Sprintf("Owner instruction %s has been open for %s with no resolution: %s",
				instruction.ID, age.Round(time.Second), firstLine(instruction.Words)),
		}
		problems = append(problems, problem)
	}
	return problems
}
