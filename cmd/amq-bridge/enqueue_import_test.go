package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestRunPutRefusesOwnerInstructionContext(t *testing.T) {
	clearPutPin(t)
	clearAgentSession(t)
	t.Setenv("AM_ME", "codex")
	root := newBridgeRoot(t, "codex")
	writeHostID(t, root, "box")
	key, err := bridge.GenerateHostKey("1")
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.WriteIdentity(root, key); err != nil {
		t.Fatal(err)
	}
	writePutPeer(t, root)
	for _, reserved := range []struct{ key, want string }{
		{"Owner_Import", "context.owner_import is reserved for amq instruction import"},
		{"Owner_Relay", "context.owner_relay is reserved for amq instruction"},
		{"Owner_Proof", "context.owner_proof is reserved for the owner's own answers"},
	} {
		message, err := format.ParseMessage(testPutMessage(t, "put-"+strings.ToLower(reserved.key), "codex", "mac/claude"))
		if err != nil {
			t.Fatal(err)
		}
		message.Header.Context = map[string]any{reserved.key: map[string]any{"schema": 1}}
		data, err := message.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := runPutWithMessage(t, root, data); err == nil || !strings.Contains(err.Error(), reserved.want) {
			t.Fatalf("%s put error = %v", reserved.key, err)
		}
		if _, err := os.Lstat(filepath.Join(root, "bridge", "tx", "mac")); !os.IsNotExist(err) {
			t.Fatalf("refused %s put created transfer state: %v", reserved.key, err)
		}
	}
}
