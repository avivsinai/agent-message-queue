package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func retroOwnerAuditAt(state board.Snapshot, cfg board.FileConfig, fresh board.Freshness, now time.Time, asJSON, wantBatch bool) int {
	if err := board.CheckFreshnessAt(board.Snapshot{Generation: state.Generation, PublishedAt: state.PublishedAt}, cfg.Board, now, fresh); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board retro:", err)
		return exitGeneral
	}
	if err := state.EvidenceError(); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board retro:", err)
		return exitGeneral
	}
	decision, batch := state.OwnerAuditGate(cfg.Board, now)
	if !wantBatch || !decision.Due {
		var err error
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			err = enc.Encode(struct {
				Schema      string    `json:"schema"`
				GeneratedAt time.Time `json:"generated_at"`
				board.OwnerAuditGateDecision
			}{board.OwnerAuditGateSchema, now, decision})
		} else {
			_, err = fmt.Fprintf(os.Stdout, "owner audit: %s\n", decision.Reason)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board retro:", err)
			return exitGeneral
		}
		if !decision.Due {
			return exitcode.ExitNotFound
		}
		return 0
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(board.NewOwnerAuditQuestion(batch)); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board retro:", err)
		return exitGeneral
	}
	return 0
}
