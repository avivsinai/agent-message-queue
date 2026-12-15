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
		seatHandle := dialogSeatHandle(m, bound)
		for i := range rows {
			rows[i].Binding = bound.name
			rows[i].Route = dialog.BoardBinding{RootID: bound.rootID, Target: bound.target, Incarnation: bound.incarnation}
			rows[i].SeatSession = bound.queueSession
			rows[i].SeatHandle = seatHandle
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

func dialogSeatHandle(m *board.Model, bound nativeGateBinding) string {
	handle := ""
	for _, conversation := range m.Conversations {
		if conversation.State != "ready" || conversation.Session != bound.queueSession || conversation.Provider != bound.harness || conversation.ID != bound.session {
			continue
		}
		for _, group := range m.Roster {
			if group.Session != conversation.Session {
				continue
			}
			for _, agents := range [][]board.RosterAgent{group.Agents, group.Quiet} {
				for _, agent := range agents {
					if agent.Handle != conversation.Handle || !agent.ValidHandle || !agent.HasReadyRecord || agent.ReadyProvider != conversation.Provider || agent.ReadySessionID != conversation.ID {
						continue
					}
					if handle != "" && handle != agent.Handle {
						return ""
					}
					handle = agent.Handle
				}
			}
		}
	}
	return handle
}
