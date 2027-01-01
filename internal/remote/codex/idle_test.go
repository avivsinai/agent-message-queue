//go:build darwin || linux

package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

// In the #3348 review, cancelling the title read incorrectly reported
// that the server had another loaded thread.
func TestIdleCheckReportsCancellationDuringRead(t *testing.T) {
	t.Chdir(t.TempDir())
	socket, server := startFakeAppServerAt(t, "daemon.sock")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server.setThreadReadHandler(func() string {
		cancel()
		return "null"
	})
	err := CheckThreadIdle(ctx, socket, "t1", "/work", func(int) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("idle check returned %v, want cancellation", err)
	}
}

// In the #3200 trial, Codex kept an idle title thread loaded after the
// first answer. Its ephemeral thread rejects queue reads.
func TestIdleChatWithTitleHelper(t *testing.T) {
	t.Chdir(t.TempDir())
	socket, server := startFakeAppServerAt(t, "daemon.sock")
	title := true
	server.setThreadReadHandler(func() string {
		if title {
			title = false
			return `{"thread":{"id":"title","ephemeral":true,"threadSource":"thread_title","status":{"type":"idle"}}}`
		}
		return `{"thread":{"id":"t1","cwd":"/work","ephemeral":false,"status":{"type":"idle"}}}`
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	peer := 0
	if err := CheckThreadIdle(ctx, socket, "t1", "/work", func(pid int) error {
		peer = pid
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if peer != os.Getpid() {
		t.Fatalf("daemon peer = %d, want %d", peer, os.Getpid())
	}
	var reads []string
	for len(server.calls) > 0 {
		call := <-server.calls
		var params struct{ ThreadID string }
		_ = json.Unmarshal(call.Params, &params)
		if params.ThreadID != "" {
			reads = append(reads, call.Method+"="+params.ThreadID)
		}
	}
	if got := fmt.Sprint(reads); got != "[thread/read=title thread/backgroundTerminals/list=t1 thread/queue/list=t1 thread/read=t1]" {
		t.Fatalf("idle check used %s", got)
	}
}
