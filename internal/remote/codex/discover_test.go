package codex

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/remote/registry"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

// Discovery lists each loaded thread of a running app-server daemon
// with the manifest config needed to attach it.
func TestDiscoverListsLoadedThreads(t *testing.T) {
	sock := fakeLoadedDaemon(t, "")
	// The socket arrives as the --codex-socket hint.
	cands, err := discoverer{}.Discover(context.Background(), registry.DiscoverRequest{Hints: map[string]string{HintSocket: sock}})
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 1 || cands[0].Kind != "codex" || cands[0].Target != "codex:0198a1b2c3d47e5f8a9b0c1d2e3f4a5b" {
		t.Fatalf("candidates = %+v", cands)
	}
	var cfg map[string]string
	if err := json.Unmarshal(cands[0].Config, &cfg); err != nil || cfg["socket"] != sock || cfg["thread"] != "0198a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b" {
		t.Fatalf("config = %s", cands[0].Config)
	}
}

// fakeLoadedDaemon serves one app-server connection on a unix socket under a
// short temp dir (sub, when set, is a subdirectory) and answers
// thread/loaded/list with one thread. It returns the socket path.
func fakeLoadedDaemon(t *testing.T, sub string) string {
	t.Helper()
	root := testenv.ShortSocketDir(t, "amqcxd")
	// root is captured by the cleanup: the sub reassignment below must not
	// narrow what RemoveAll deletes, or the parent (holding control.sock
	// callers may have placed) leaks on every green run.
	dir := root
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if sub != "" {
		dir = filepath.Join(dir, sub)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sock := filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		ws, err := acceptServerWS(conn)
		if err != nil {
			return
		}
		for {
			payload, err := ws.readText()
			if err != nil {
				return
			}
			var msg rpcMessage
			if json.Unmarshal(payload, &msg) != nil || msg.ID == nil {
				continue
			}
			result := `{"userAgent":"fake"}`
			if msg.Method == "thread/loaded/list" {
				result = `{"data":["0198a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"]}`
			}
			_ = ws.writeText([]byte(`{"jsonrpc":"2.0","id":` + string(*msg.ID) + `,"result":` + result + `}`))
		}
	}()
	return sock
}
