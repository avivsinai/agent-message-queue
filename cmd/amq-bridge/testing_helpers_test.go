package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func newBridgeRoot(t *testing.T, agent string) string {
	t.Helper()
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, agent); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeHostID(t *testing.T, root, host string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bridge.HostIDPath(root), []byte(host+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func testHostKey(host, generation string) bridge.HostKey {
	if generation == "" {
		generation = defaultKeyGeneration
	}
	sum := sha256.Sum256([]byte("amq-bridge-test-seed:" + host))
	return bridge.HostKey{Generation: generation, Private: ed25519.NewKeyFromSeed(sum[:ed25519.SeedSize])}
}

func ensureHostID(t *testing.T, root, host string) {
	t.Helper()
	if _, err := os.Lstat(bridge.HostIDPath(root)); err == nil {
		got, loadErr := bridge.LoadHostID(root)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		if got != host {
			t.Fatalf("host-id = %q, want %q", got, host)
		}
		return
	}
	writeHostID(t, root, host)
}

func ensureTrusted(t *testing.T, root, sourceHost string) {
	t.Helper()
	if _, err := os.Lstat(bridge.TrustedPath(root, sourceHost)); err == nil {
		return
	}
	key := testHostKey(sourceHost, defaultKeyGeneration)
	if err := bridge.WriteTrusted(root, sourceHost, key.Public(), defaultKeyGeneration); err != nil {
		t.Fatal(err)
	}
}

func testMessage(t *testing.T, id, thread, from, body string) []byte {
	t.Helper()
	data, err := (format.Message{
		Header: format.Header{
			Schema:  1,
			ID:      id,
			From:    from,
			To:      []string{"claude"},
			Thread:  thread,
			Created: time.Date(2026, 8, 20, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		},
		Body: body,
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// testSignedEnvelope builds a valid, signed envelope with a custom payload
// and distinct message/thread ids (helper for multi-envelope poll tests).

func ensurePeerAndTrust(t *testing.T, root, name string, xPublic [32]byte) error {
	t.Helper()
	host, err := xferv3.ParseHost(name)
	if err != nil {
		return err
	}
	peer, err := xferv3.NewPeer(host, nil, xPublic)
	if err != nil {
		return err
	}
	if err := xferv3.StorePeer(root, peer); err != nil {
		return err
	}
	ensureTrusted(t, root, name)
	return nil
}
