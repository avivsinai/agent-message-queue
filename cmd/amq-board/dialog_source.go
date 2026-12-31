package main

import (
	"context"
	"errors"
	"log"
	"os"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// dialogCards enumerates bindings whose physical root passes the board's
// verified membership check. A mailbox binding also needs its seat on the
// roster. The caller attaches the tool approvals first: a gated request that
// they show or have settled gets no dialog card.
// OpenDialogs owns per-record corruption isolation; a failed binding leaves
// healthy cards and a fixed incomplete-reading notice.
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
	bindings, err := boardBindings(m.BaseRoot, roots)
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
		name, mailbox := bound.record.Name, bound.record.Mailbox()
		seatHandle := dialogSeatHandle(m, bound)
		if mailbox && seatHandle == "" {
			continue
		}
		dir, err := dialog.DirRead(name)
		if err != nil {
			unavailable = true
			log.Printf("amq-board: dialog binding=%q skipped: %q", name, err)
			continue
		}
		rows, ended, err := board.OpenDialogs(dir, now)
		if err != nil {
			unavailable = true
			log.Printf("amq-board: dialog binding=%q skipped: %q", name, err)
			continue
		}
		rows = slices.DeleteFunc(rows, func(row board.DialogItem) bool {
			if dialog.HookGone(row.Request) {
				row.Ended = true
				ended = append(ended, row)
				return true
			}
			// A signed-owner request has no terminal prompt to answer.
			return mailbox && (m.ToolApprovals.Holds(row.Request) || dialog.ExternalCommand(row.Request) != "")
		})
		for i := range rows {
			rows[i].Binding = name
			rows[i].Mailbox = mailbox
			rows[i].Route = bound.proof
			rows[i].SeatSession = bound.queueSession
			rows[i].SeatHandle = seatHandle
			if rows[i].TerminalReason == "" && !dialog.BoardServes(bound.record, rows[i].Request) {
				rows[i].TerminalReason = board.DialogTerminalReason
			}
		}
		items = append(items, rows...)
		for _, row := range ended {
			row.SeatSession, row.SeatHandle = bound.queueSession, seatHandle
			items = append(items, row)
		}
	}
	m.Inbox.DialogsUnavailable = unavailable
	board.AttachDialogs(m, items)
	board.FoldDialogOverlayRevision(m)
	return nil
}

// dialogSeatHandle is the roster seat of bound, or "" when the roster does not
// prove one. A mailbox binding names its seat; a native binding reaches it
// through the seat's ready conversation.
func dialogSeatHandle(m *board.Model, bound boardBinding) string {
	if bound.record.Mailbox() {
		for _, group := range m.Roster {
			if group.Session != bound.queueSession {
				continue
			}
			for _, agents := range [][]board.RosterAgent{group.Agents, group.Quiet} {
				for _, agent := range agents {
					if agent.Handle == bound.record.Handle && agent.ValidHandle && !agent.Human {
						return agent.Handle
					}
				}
			}
		}
		return ""
	}
	handle := ""
	for _, conversation := range m.Conversations {
		if conversation.State != "ready" || conversation.Session != bound.queueSession || conversation.Provider != bound.record.Harness || conversation.ID != bound.record.NativeSession {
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
