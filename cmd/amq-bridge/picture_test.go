package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestRunPutRefusesImageForUnresolvedRemoteModel(t *testing.T) {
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
	host, _ := xferv3.ParseHost("mac")
	handle, _ := xferv3.ParseHandle("claude")
	peer, err := xferv3.NewPeer(host, []xferv3.Handle{handle}, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	message, err := format.ParseMessage(testPutMessage(t, "put-picture", "codex", "mac/claude"))
	if err != nil {
		t.Fatal(err)
	}
	message.Body = "[image: agents/codex/remote-files/id_0_abc.png]"
	data, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := runPutWithMessage(t, root, data); err == nil || !strings.Contains(err.Error(), "code=recipient_unknown") {
		t.Fatalf("image put error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "bridge", "tx", "mac")); !os.IsNotExist(err) {
		t.Fatalf("refused image put created transfer state: %v", err)
	}
}
