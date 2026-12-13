package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

// Review finding on #2435: extraction must retain exit 3 when the transport
// executable is absent.
func TestDialExchangeMissingTransportExitCode(t *testing.T) {
	root := newBridgeRoot(t, "local")
	writeHostID(t, root, "mac")
	err := runDialExchange(root, "linux", bridge.DialConfig{
		Root: root, Peer: "linux", RemoteRoot: "/srv/amq", RemoteBin: "/opt/amq/amq-bridge",
		Argv: []string{filepath.Join(t.TempDir(), "missing-transport")}, Path: os.Getenv("PATH"),
		Timeout: time.Second, Interval: time.Second,
	})
	var command commandError
	if !errors.As(err, &command) || command.code != 3 {
		t.Fatalf("missing transport error = %v, want commandError exit 3", err)
	}
}
