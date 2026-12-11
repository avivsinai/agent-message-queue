package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

// A changed record logs exactly one line and applies on the attempt that
// reads it; reruns with the same record log nothing.
func TestUpDialerLogsChangedRecordOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := newBridgeRoot(t, "mac")
	host, err := xferv3.ParseHost("linux")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(host, nil, [32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var logs []string
	current := bridge.DialConfig{Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/bin/a",
		Argv: []string{"/bin/true"}, Path: os.Getenv("PATH"), Timeout: time.Second, Interval: time.Minute}
	scheduler := newUpDialScheduler(upDialSchedulerConfig{
		root: root, peers: []string{"linux"}, now: func() time.Time { return now },
		load: func(string, string) (bridge.DialConfig, error) { return current, nil },
		dial: func(context.Context, string, string, bridge.DialConfig) error { return nil },
		logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	})
	defer scheduler.close()
	scheduler.tick(now)
	scheduler.tick(now.Add(time.Second))
	for _, log := range logs {
		if strings.Contains(log, "record changed") {
			t.Fatalf("unchanged record logged a change: %v", logs)
		}
	}
	current.Timeout += time.Second
	logs = nil
	// The first attempt's goroutine settles before the next arm: running
	// gates the tick, and the dial runs off the scheduler.
	for deadline := time.Now().Add(time.Second); ; {
		scheduler.mu.Lock()
		running := scheduler.peers["linux"].running
		scheduler.mu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first dial never settled")
		}
		time.Sleep(time.Millisecond)
	}
	// A changed record applies on the next attempt; arm one via the tx
	// debounce, then run the attempts.
	scheduler.txChanged("linux")
	scheduler.tick(now.Add(2 * time.Second))
	scheduler.tick(now.Add(2*time.Second + scheduler.debounce))
	changed := 0
	for _, log := range logs {
		if strings.Contains(log, "record changed") {
			changed++
		}
	}
	if changed != 1 {
		t.Fatalf("changed record logged %d lines, want 1: %v", changed, logs)
	}
}
