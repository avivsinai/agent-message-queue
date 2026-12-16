package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestRunPutRefusesReservedPictureContext(t *testing.T) {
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
	message, err := format.ParseMessage(testPutMessage(t, "put-picture", "codex", "mac/claude"))
	if err != nil {
		t.Fatal(err)
	}
	message.Body = "[image: agents/codex/remote-files/id_0_abc.png]"
	message.Header.Context = map[string]any{"pictures": []any{map[string]any{"ref": "agents/codex/remote-files/id_0_abc.png"}}}
	data, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := runPutWithMessage(t, root, data); err == nil || !strings.Contains(err.Error(), "code=reserved_context") {
		t.Fatalf("image put error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "bridge", "tx", "mac")); !os.IsNotExist(err) {
		t.Fatalf("refused image put created transfer state: %v", err)
	}
}
