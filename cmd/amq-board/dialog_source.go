package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// dialogCards enumerates only bindings rooted in this board's base or one of
// its declared sessions. OpenDialogs owns per-record corruption isolation.
func dialogCards(ctx context.Context, m *board.Model, now time.Time) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	bindings, err := binding.List()
	if errors.Is(err, binding.ErrNone) || errors.Is(err, os.ErrNotExist) {
		board.AttachDialogs(m, nil)
		return nil
	}
	if err != nil {
		return err
	}
	var items []board.DialogItem
	for _, bound := range bindings {
		if bound.Removed != "" {
			continue
		}
		root, handle := bound.Root, bound.Handle
		if !bound.Mailbox() && bound.Seat.Handle != "" {
			root, handle = bound.Seat.Root, bound.Seat.Handle
		}
		session, member := dialogBoardSession(m, root)
		if !member {
			continue
		}
		dir, err := dialog.DirRead(bound.Name)
		if err != nil {
			log.Printf("amq-board: dialog binding=%q skipped: %q", bound.Name, err)
			continue
		}
		rows, err := board.OpenDialogs(dir, now)
		if err != nil {
			log.Printf("amq-board: dialog binding=%q skipped: %q", bound.Name, err)
			continue
		}
		for i := range rows {
			rows[i].Binding = bound.Name
			rows[i].SeatSession, rows[i].SeatHandle = session, handle
		}
		items = append(items, rows...)
	}
	board.AttachDialogs(m, items)
	return nil
}

func dialogBoardSession(m *board.Model, root string) (string, bool) {
	if root == "" || m.BaseRoot == "" {
		return "", false
	}
	if canonicalDialogPath(root) == canonicalDialogPath(m.BaseRoot) {
		return "", true
	}
	for _, session := range m.Sessions {
		if canonicalDialogPath(root) == canonicalDialogPath(filepath.Join(m.BaseRoot, session)) {
			return session, true
		}
	}
	return "", false
}

func canonicalDialogPath(path string) string {
	if path == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}
