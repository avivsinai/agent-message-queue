package main

import (
	"context"
	"errors"
	"log"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// dialogCards enumerates native bindings whose physical root and recorded
// session pass the board's verified membership check. OpenDialogs owns
// per-record corruption isolation; a failed binding leaves healthy cards and
// a fixed incomplete-reading notice.
func dialogCards(ctx context.Context, m *board.Model, now time.Time) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	incomplete := func(err error) error {
		m.Inbox.DialogsUnavailable = true
		board.AttachDialogs(m, nil)
		board.FoldDialogOverlayRevision(m)
		return err
	}
	roots, err := board.ToolApprovalQueueRoots(m)
	if err != nil {
		return incomplete(nil)
	}
	bindings, err := nativeGateBindings(m.BaseRoot, roots)
	if errors.Is(err, binding.ErrNone) || errors.Is(err, os.ErrNotExist) {
		board.AttachDialogs(m, nil)
		board.FoldDialogOverlayRevision(m)
		return nil
	}
	if err != nil {
		return incomplete(nil)
	}
	var items []board.DialogItem
	unavailable := false
	for _, bound := range bindings {
		dir, err := dialog.DirRead(bound.name)
		if err != nil {
			unavailable = true
			log.Printf("amq-board: dialog binding=%q skipped: %q", bound.name, err)
			continue
		}
		rows, err := board.OpenDialogs(dir, now)
		if err != nil {
			unavailable = true
			log.Printf("amq-board: dialog binding=%q skipped: %q", bound.name, err)
			continue
		}
		for i := range rows {
			rows[i].Binding = bound.name
			rows[i].SeatSession = bound.queueSession
			if rows[i].TerminalReason == "" && (rows[i].Request.Harness != bound.harness || rows[i].Request.Session != bound.session) {
				rows[i].TerminalReason = board.DialogTerminalReason
			}
		}
		items = append(items, rows...)
	}
	m.Inbox.DialogsUnavailable = unavailable
	board.AttachDialogs(m, items)
	board.FoldDialogOverlayRevision(m)
	return nil
}
