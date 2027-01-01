package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// CheckThreadIdle reads the local daemon without attaching, subscribing, or
// answering questions. Verify the kernel peer on this same connection before
// sending the thread ID. A daemon can restart on an unchanged socket path.
func CheckThreadIdle(ctx context.Context, socket, thread, cwd string, verify func(pid int) error) (result error) {
	defer func() {
		if err := ctx.Err(); err != nil {
			result = fmt.Errorf("the local Codex idle check did not finish: %w", err)
		}
	}()
	ws, err := dialUnixWSContext(ctx, socket, 3*time.Second)
	if err != nil {
		return errors.New("the local Codex server is unreachable")
	}
	// The wake holds delivery only through the caller's deadline. Interrupt
	// even a blocked close frame when that budget runs out.
	defer context.AfterFunc(ctx, ws.poison)()
	client := newClient(ws, Handlers{})
	defer func() { _ = client.Close() }()
	pid, err := daemonPeerPID(ws.conn.(*net.UnixConn), socket)
	if err != nil || verify == nil || thread == "" || cwd == "" {
		return errors.New("the Codex server or thread identity is incomplete")
	}
	if err := verify(pid); err != nil {
		return err
	}
	if version, err := initializeAMQ(ctx, client); err != nil || !launch.CodexDaemonReleaseReadable(version) {
		return errors.New("the Codex server did not identify itself")
	}
	// A TUI can change chats without changing its process arguments. The
	// server exposes its loaded threads, but no per-terminal subscription.
	var loaded struct {
		Data       []string
		NextCursor json.RawMessage
	}
	if err := client.Call(ctx, "thread/loaded/list", struct{}{}, &loaded); err != nil ||
		!slices.Contains(loaded.Data, thread) || len(loaded.Data) > 2 || string(loaded.NextCursor) != "null" {
		return errors.New("the server cannot isolate the loaded Codex chat for this seat")
	}
	// Codex can retain an ephemeral title generator alongside its only
	// user chat. Never treat another chat or a running helper as disposable.
	if len(loaded.Data) == 2 {
		other := loaded.Data[0]
		if other == thread {
			other = loaded.Data[1]
		}
		if other == "" || other == thread || readIdleThread(ctx, client, other, "", true) != nil {
			return errors.New("the server has another loaded Codex thread")
		}
	}
	// Queue inspection applies to the saved chat. Ephemeral title threads
	// have no stored message queue.
	params := map[string]string{"threadId": thread}
	for _, list := range []struct{ method, what string }{
		{"thread/backgroundTerminals/list", "background terminals"},
		{"thread/queue/list", "queued messages"},
	} {
		var page struct {
			Data       []json.RawMessage
			NextCursor json.RawMessage
		}
		if err := client.Call(ctx, list.method, params, &page); err != nil || page.Data == nil {
			return fmt.Errorf("the Codex server could not confirm the list of %s", list.what)
		}
		if len(page.Data) != 0 || string(page.NextCursor) != "null" {
			return fmt.Errorf("the Codex server reports %s or more pages to check", list.what)
		}
	}
	return readIdleThread(ctx, client, thread, cwd, false)
}

func readIdleThread(ctx context.Context, client *Client, thread, cwd string, title bool) error {
	// Read status last. An active turn includes a turn awaiting permission
	// or a user answer. Missing and unknown statuses cannot prove idleness.
	var read struct {
		Thread struct {
			ID, Cwd      string
			Ephemeral    *bool
			ThreadSource string
			Status       struct {
				Type        string
				ActiveFlags []string
			}
		}
	}
	if err := client.Call(ctx, "thread/read", map[string]string{"threadId": thread}, &read); err != nil ||
		read.Thread.ID != thread || read.Thread.Ephemeral == nil || *read.Thread.Ephemeral != title ||
		title && read.Thread.ThreadSource != "thread_title" || !title && read.Thread.Cwd != cwd {
		return errors.New("the Codex server did not confirm the exact thread and folder")
	}
	if read.Thread.Status.Type != "idle" || len(read.Thread.Status.ActiveFlags) != 0 {
		return errors.New("the Codex server did not confirm an idle thread with no open question")
	}
	return ctx.Err()
}
