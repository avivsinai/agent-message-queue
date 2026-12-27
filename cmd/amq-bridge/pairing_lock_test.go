//go:build unix

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// storeTestPeer writes the peer file of host with the exchange key of key.
func storeTestPeer(t *testing.T, root, host string, key bridge.HostKey) [32]byte {
	t.Helper()
	parsed, err := xferv3.ParseHost(host)
	if err != nil {
		t.Fatal(err)
	}
	static, err := xferv3.StaticFromSeed(key.Private.Seed())
	if err != nil {
		t.Fatal(err)
	}
	peer, err := xferv3.NewPeer(parsed, nil, static.Public())
	if err != nil {
		t.Fatal(err)
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		t.Fatal(err)
	}
	return static.Public()
}

// holdPairingLock is a second command that is busy with the pairing.
func holdPairingLock(t *testing.T, root, host string) (release func()) {
	t.Helper()
	dir := filepath.Join(root, "bridge", "pairing")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	release, ok, err := lock.TryExclusive(filepath.Join(dir, host+".lock"))
	if err != nil || !ok {
		t.Fatalf("hold pairing lock: ok=%v err=%v", ok, err)
	}
	return release
}

// Bead agent-message-queue-jgyj.1: an exchange that started while a key
// replacement was between its two files used the new signing key with the old
// exchange key.
func TestExchangeNeverReadsAPairingBetweenItsTwoFiles(t *testing.T) {
	root := newBridgeRoot(t, "codex")
	ensureHostID(t, root, "mac")
	if err := bridge.WriteIdentity(root, testHostKey("mac", "1")); err != nil {
		t.Fatal(err)
	}
	ensureTrusted(t, root, "box")
	storeTestPeer(t, root, "box", testHostKey("box", "1"))
	replacement := testHostKey("box-replacement", "2")

	synctest.Test(t, func(t *testing.T) {
		release := holdPairingLock(t, root, "box")
		if err := bridge.ReplaceTrusted(root, "box", replacement.Public(), "2"); err != nil {
			t.Fatal(err)
		}
		type result struct {
			state xferv3.HostState
			err   error
		}
		read := make(chan result, 1)
		go func() {
			state, err := loadHostState(root, "box")
			read <- result{state, err}
		}()
		// The reader has now either returned or waits for the lock.
		synctest.Wait()
		early := len(read) == 1
		exchangeKey := storeTestPeer(t, root, "box", replacement)
		release()
		got := <-read
		if got.err != nil {
			t.Fatal(got.err)
		}
		if early || !bytes.Equal(got.state.Snap.PeerKey, replacement.Public()) || got.state.Snap.X25519 != exchangeKey {
			t.Fatalf("read between the two files: early=%v new signing key=%v new exchange key=%v", early,
				bytes.Equal(got.state.Snap.PeerKey, replacement.Public()), got.state.Snap.X25519 == exchangeKey)
		}
	})
}

// Bead agent-message-queue-jgyj.1: each command that changes a pairing wrote
// its files while another command was busy with the same pairing.
func TestPairingWritersWaitForTheCommandThatHoldsThePairing(t *testing.T) {
	next := testHostKey("box-replacement", "2")
	line := testPairingLine(t, "box", next)
	record := filepath.Join(t.TempDir(), "record")
	if err := os.WriteFile(record, []byte(line.Record+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := xferv3.FormatLine(line.Host, line.Record, "", line.X25519)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		paired bool
		args   []string
	}{
		{"peer add", false, []string{"peer", "add", "--from-line", raw, "--confirm-fingerprint", line.Fingerprint()}},
		{"peer add replace", true, []string{"peer", "add", "--replace", "--from-line", raw, "--confirm-fingerprint", line.Fingerprint()}},
		{"peer remove", true, []string{"peer", "remove", "--host", "box", "--confirm-host", "box"}},
		{"trust add", false, []string{"trust", "add", "--from", record}},
		{"trust add replace", true, []string{"trust", "add", "--replace", "--from", record}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newBridgeRoot(t, "codex")
			if tc.paired {
				ensureTrusted(t, root, "box")
				storeTestPeer(t, root, "box", testHostKey("box", "1"))
			}
			files := func() string {
				trusted, _ := os.ReadFile(bridge.TrustedPath(root, "box"))
				peer, _ := os.ReadFile(filepath.Join(root, "bridge", "peers", "box.json"))
				return string(trusted) + string(peer)
			}
			before := files()
			synctest.Test(t, func(t *testing.T) {
				release := holdPairingLock(t, root, "box")
				done := make(chan error, 1)
				go func() { done <- runBridge(append(tc.args, "--root", root)) }()
				synctest.Wait()
				during := files()
				release()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if during != before {
					t.Fatalf("the command wrote while the pairing was held:\n%s", during)
				}
			})
			if files() == before {
				t.Fatal("the command changed nothing after the pairing was free")
			}
		})
	}
}

func testPairingLine(t *testing.T, host string, key bridge.HostKey) xferv3.Line {
	t.Helper()
	parsed, err := xferv3.ParseHost(host)
	if err != nil {
		t.Fatal(err)
	}
	static, err := xferv3.StaticFromSeed(key.Private.Seed())
	if err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf("host=%s generation=%s public=%x", host, key.Generation, key.Public())
	return xferv3.Line{Host: parsed, Record: record, X25519: static.Public()}
}
