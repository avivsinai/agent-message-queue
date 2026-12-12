//go:build unix

package main

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found the stdio server started without a writer lease.
func TestStdioRefusesPausedQueue(t *testing.T) {
	amq, server := binaries(t)
	root := initQueue(t, amq)
	if err := zapgate.SlotAdd(root, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	code, stderr := runACPExpectingFailure(t, server, nil, "AM_ROOT="+root, "AM_ME="+testMe, "AMQ_ACP_TO="+testTo)
	if code != 6 || !strings.Contains(stderr, "ZAP_GATE_CLOSED") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}
