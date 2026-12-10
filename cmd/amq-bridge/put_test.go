package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

func TestRunPutWritesPinnedTransferFromPayloadSource(t *testing.T) {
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
	message := testMessage(t, "put-source", "p2p/codex__claude", "codex", "remote hello")
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = read
	t.Cleanup(func() { os.Stdin = oldStdin })
	go func() { _, _ = write.Write(message); _ = write.Close() }()
	if err := runPut([]string{"--root", root, "--dest-alias", "mac/claude"}); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Join(root, "bridge", "tx", "mac"))
	if err != nil || len(files) != 1 {
		t.Fatalf("transfer files = %v, err = %v", files, err)
	}
}

func TestRunPutRefusesInvalidSourceOrUnpinnedHost(t *testing.T) {
	root := newBridgeRoot(t, "codex")
	writeHostID(t, root, "box")
	host, _ := xferv3.ParseHost("mac")
	handle, _ := xferv3.ParseHandle("claude")
	peer, err := xferv3.NewPeer(host, []xferv3.Handle{handle}, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	unpinnedRoot := newBridgeRoot(t, "codex")
	writeHostID(t, unpinnedRoot, "box")
	for _, test := range []struct {
		root   string
		source string
		dest   string
		want   string
	}{
		{root, "mac/codex", "mac/claude", "local handle"},
		{unpinnedRoot, "codex", "mac/claude", "not pinned"},
	} {
		message := testMessage(t, "put-refusal", "p2p/codex__claude", test.source, "must not queue")
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		oldStdin := os.Stdin
		os.Stdin = read
		go func() { _, _ = write.Write(message); _ = write.Close() }()
		err = runPut([]string{"--root", test.root, "--dest-alias", test.dest})
		os.Stdin = oldStdin
		_ = read.Close()
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("source %q: error = %v, want %q", test.source, err, test.want)
		}
	}
}
