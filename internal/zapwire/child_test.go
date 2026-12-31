//go:build !windows

package zapwire_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

// A7: the real companion serves Probe over pinned Noise, not an in-memory pipe.
// HOME mutation and the child process are intentional CI-only boundaries.
func TestRealCompanionProbe(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("real child with isolated HOME runs in CI")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(home, "amq-zap")
	if err := testenv.BuildGoProgram(context.Background(), testenv.GoBuildOptions{
		Output:   binary,
		Packages: []string{filepath.Join(moduleRoot(t), "cmd", "amq-zap")},
	}); err != nil {
		t.Fatalf("build companion: %v", err)
	}
	t.Setenv("HOME", home)
	serverRoot := filepath.Join(home, "server")
	clientWorkspace := filepath.Join(home, "client-workspace")
	clientRoot := filepath.Join(clientWorkspace, "client")
	if err := os.MkdirAll(clientWorkspace, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{serverRoot, clientRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
	}
	writeIdentity := func(root, name string, seed byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bridge.HostIDPath(root), []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		key := ed25519.NewKeyFromSeed(bytesRepeat(seed))
		if err := bridge.WriteIdentity(root, bridge.HostKey{Generation: "1", Private: key}); err != nil {
			t.Fatal(err)
		}
	}
	writeIdentity(serverRoot, "server", 1)
	writeIdentity(clientRoot, "client", 2)
	serverStatic, err := xferv3.StaticFromSeed(bytesRepeat(1))
	if err != nil {
		t.Fatal(err)
	}
	clientStatic, err := xferv3.StaticFromSeed(bytesRepeat(2))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		root, peer string
		public     [32]byte
	}{{serverRoot, "client", clientStatic.Public()}, {clientRoot, "server", serverStatic.Public()}} {
		host, err := xferv3.ParseHost(item.peer)
		if err != nil {
			t.Fatal(err)
		}
		peer, err := xferv3.NewPeer(host, nil, item.public)
		if err != nil {
			t.Fatal(err)
		}
		if item.root == serverRoot {
			if err := bridge.WriteTrusted(serverRoot, "client", ed25519.NewKeyFromSeed(bytesRepeat(2)).Public().(ed25519.PublicKey), "1"); err != nil {
				t.Fatal(err)
			}
		}
		if item.root == clientRoot {
			handle, err := xferv3.ParseHandle("client")
			if err != nil {
				t.Fatal(err)
			}
			peer, err = xferv3.NewPeer(host, []xferv3.Handle{handle}, item.public)
			if err != nil {
				t.Fatal(err)
			}
			if err := bridge.WriteTrusted(clientRoot, "server", ed25519.NewKeyFromSeed(bytesRepeat(1)).Public().(ed25519.PublicKey), "1"); err != nil {
				t.Fatal(err)
			}
		}
		if err := xferv3.StorePeer(item.root, peer); err != nil {
			t.Fatal(err)
		}
	}
	control := filepath.Join(home, "control")
	if err := os.MkdirAll(control, 0o700); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(serverRoot)
	if err != nil {
		t.Fatal(err)
	}
	serverHome := filepath.Join(home, "server-home")
	if err := os.MkdirAll(serverHome, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", serverHome)
	incarnation := strings.Repeat("a", 32)
	localHost, err := xferv3.ParseHost("server")
	if err != nil {
		t.Fatal(err)
	}
	handle, err := xferv3.ParseHandle("client")
	if err != nil {
		t.Fatal(err)
	}
	dest, err := xferv3.ParseDest("client/client")
	if err != nil {
		t.Fatal(err)
	}
	message, err := xferv3.ParseMessageID("pending-transfer")
	if err != nil {
		t.Fatal(err)
	}
	thread, err := xferv3.ParseThreadID("p2p/client__client")
	if err != nil {
		t.Fatal(err)
	}
	record, err := xferv3.NewRecord(localHost, handle, dest, message, thread, []byte("pending transfer"))
	if err != nil {
		t.Fatal(err)
	}
	localKey, err := bridge.LoadIdentity(serverRoot)
	if err != nil {
		t.Fatal(err)
	}
	pendingID, err := xferv3.PutTx(serverRoot, localKey.Private, record, []byte("pending transfer"))
	if err != nil {
		t.Fatal(err)
	}
	expectedTransfers := map[string]bool{pendingID.String(): true}
	for i := range 100 {
		message, err := xferv3.ParseMessageID(fmt.Sprintf("pending-transfer-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		record, err := xferv3.NewRecord(localHost, handle, dest, message, thread, []byte("pending transfer"))
		if err != nil {
			t.Fatal(err)
		}
		id, err := xferv3.PutTx(serverRoot, localKey.Private, record, []byte("pending transfer"))
		if err != nil {
			t.Fatal(err)
		}
		expectedTransfers[id.String()] = true
	}
	if err := zapslot.Add(zapslot.Slot{Version: 1, Env: "test", Root: serverRoot, RootIdentity: identity, Workspace: home, Control: control, PeerHostID: "client", Incarnation: incarnation, Created: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(home, "dial-transport")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexport HOME='"+serverHome+"'\nexec \"$@\" 2>\"$HOME/server.err\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	dial, err := bridge.NewDialConfig(clientRoot, "server", serverRoot, binary, []string{wrapper}, time.Minute, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	if _, err := bridge.SaveDialConfig(dial); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(clientRoot, "client"); err != nil {
		t.Fatal(err)
	}
	clientControl := filepath.Join(home, "client-control")
	if err := os.MkdirAll(clientControl, 0o700); err != nil {
		t.Fatal(err)
	}
	clientIdentity, err := fsq.StableTreeIdentity(clientRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := zapslot.Add(zapslot.Slot{Version: 1, Env: "test", Root: clientRoot, RootIdentity: clientIdentity, Workspace: clientWorkspace, Control: clientControl, PeerHostID: "server", Incarnation: strings.Repeat("b", 32), Created: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clientWorkspace, ".gitignore"), []byte("/client/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(clientWorkspace, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clientWorkspace, ".amq", "zap.json"), []byte(`{"version":1,"env":"test","root":"client","sessions":[],"repositories":[{"id":"app","worktrees":["app"]}],"seats":["client"],"tracker":{"kind":"none","remote":""}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "Fixture"}, {"config", "user.email", "fixture@example.invalid"}, {"add", ".gitignore", ".amq/zap.json"}, {"commit", "-qm", "declare scope"}, {"worktree", "add", "-q", "-b", "fixture", "app"}} {
		cmd := exec.Command("git", append([]string{"-C", clientWorkspace}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	idleBin := filepath.Join(home, "idle-bin")
	if err := os.MkdirAll(idleBin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(idleBin, "ps"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	plan := exec.Command(binary, "plan", "test", "--to", "server", "--no-handoff", "client", "--json")
	plan.Env = append(os.Environ(), "PATH="+idleBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	plan.Stdout = &stdout
	plan.Stderr = &stderr
	if err := plan.Run(); err != nil {
		serverError, _ := os.ReadFile(filepath.Join(serverHome, "server.err"))
		t.Fatalf("plan: %v: stdout %s stderr %s server %s", err, stdout.String(), stderr.String(), serverError)
	}
	var report struct {
		Destination struct {
			DstSlotIncarnation string `json:"dst_slot_incarnation"`
			PendingTransfers   *struct {
				Count     int `json:"count"`
				Transfers []struct {
					ID  string        `json:"id"`
					Age time.Duration `json:"age"`
				} `json:"transfers"`
			} `json:"pending_transfers"`
		} `json:"destination"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode plan: %v: %s", err, stdout.String())
	}
	// A non-SSH saved command must reach the registered slot on the first
	// dial; the same incarnation must answer on every reconnect.
	if report.Destination.DstSlotIncarnation != incarnation {
		t.Fatalf("plan destination slot incarnation = %q, want %q", report.Destination.DstSlotIncarnation, incarnation)
	}
	pending := report.Destination.PendingTransfers
	if pending == nil || pending.Count != len(expectedTransfers) || len(pending.Transfers) != len(expectedTransfers) {
		t.Fatalf("plan pending transfers = %+v", pending)
	}
	previous := ""
	for _, transfer := range pending.Transfers {
		if transfer.ID <= previous || !expectedTransfers[transfer.ID] || transfer.Age < 0 {
			t.Fatalf("paged transfer %q after %q in %+v", transfer.ID, previous, pending.Transfers)
		}
		delete(expectedTransfers, transfer.ID)
		previous = transfer.ID
	}
	if len(expectedTransfers) != 0 {
		t.Fatalf("paged plan omitted transfers: %v", expectedTransfers)
	}

	if err := zapwire.DialConfigured(context.Background(), clientRoot, "server", func(ctx context.Context, peer zaptx.Peer) error {
		answer, err := peer.Probe(ctx, zaptx.Probe{Proto: zapwire.Protocol, Env: "test", SrcSlot: strings.Repeat("b", 32)})
		if err != nil {
			return err
		}
		if answer.DstSlotIncarnation != incarnation || !answer.DstSlotReserved || answer.Gate.State != "open" {
			t.Fatalf("probe = %+v", answer)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := zapwire.DialConfigured(context.Background(), clientRoot, "server", func(ctx context.Context, peer zaptx.Peer) error {
		hello, err := peer.Hello(ctx, zaptx.Hello{Proto: zapwire.Protocol, Versions: zapwire.LocalVersions("dev"), Tx: strings.Repeat("1", 32), Env: "test", SrcSlot: strings.Repeat("b", 32), DstSlot: incarnation, Role: zaptx.Source, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)})
		if err != nil {
			return err
		}
		if hello.Versions["zap_proto"] != "1" {
			t.Fatalf("hello = %+v", hello)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func bytesRepeat(value byte) []byte {
	out := make([]byte, ed25519.SeedSize)
	for i := range out {
		out[i] = value
	}
	return out
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate module root")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}
