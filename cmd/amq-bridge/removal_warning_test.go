package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestRemovedBridgeCommandsRefuseWithReplacement(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	config := writeEnqueueConfigFile(t, t.TempDir(), EnqueueConfigFile{
		Root: root, SourceHost: "host-a", SourceHandle: "sender", AllowedDestAliases: []string{"host-b/receiver"},
	})
	stdin := testMessage(t, "removed-enqueue", "thread-removed", "sender", "must not be written")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "ring", args: []string{"ring", "grokbot", "--help"}, want: "amq-bridge ring was removed. There is no replacement command. The CLI exits with code 2.\n"},
		{name: "top_level_loop", args: []string{"--rendezvous", "https://example.invalid"}, want: "amq-bridge: the HTTPS rendezvous loop was removed. Use the v3 peer exchange (amq-bridge peer, sync, apply-file). The CLI exits with code 2.\n"},
		{name: "unpinned_enqueue", args: []string{"enqueue", "--config", config, "--dest-alias", "host-b/receiver"}, want: "amq-bridge enqueue: an unpinned destination was removed. Pin the peer with \"amq-bridge peer add\". The CLI exits with code 2.\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldStdin := os.Stdin
			rIn, wIn, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := wIn.Write(stdin); err != nil {
				t.Fatal(err)
			}
			_ = wIn.Close()
			os.Stdin = rIn
			stdout, stderr := captureTestOutput(t, func() {
				err = runBridge(tc.args)
			})
			os.Stdin = oldStdin
			_ = rIn.Close()
			var exit exitError
			if !errors.As(err, &exit) || exit.code != 2 {
				t.Fatalf("error=%v, want exit 2", err)
			}
			if stderr != tc.want || stdout != "" {
				t.Fatalf("stderr=%q want=%q stdout=%q", stderr, tc.want, stdout)
			}
			if tc.name == "unpinned_enqueue" {
				if _, err := os.Stat(filepath.Join(root, "bridge", "outbox")); !os.IsNotExist(err) {
					t.Fatalf("unpinned enqueue wrote an outbox: %v", err)
				}
			}
		})
	}
}
