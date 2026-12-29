//go:build unix

package main

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

// addTestPairing stores the pairing with host through the command that an
// operator runs.
func addTestPairing(t *testing.T, root string, line xferv3.Line, extra ...string) {
	t.Helper()
	raw, err := xferv3.FormatLine(line.Host, line.Record, "", line.X25519)
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{"--root", root, "--from-line", raw, "--allow-in", "codex", "--confirm-fingerprint", line.Fingerprint()}, extra...)
	if err := runPeerAdd(args); err != nil {
		t.Fatal(err)
	}
}

// pairedTestRoots returns the roots of two hosts that are paired with each
// other, and the pairing line of box.
func pairedTestRoots(t *testing.T) (mac, box string, boxLine xferv3.Line) {
	t.Helper()
	mac, box = newBridgeRoot(t, "codex"), newBridgeRoot(t, "codex")
	for host, root := range map[string]string{"mac": mac, "box": box} {
		ensureHostID(t, root, host)
		if err := bridge.WriteIdentity(root, testHostKey(host, "1")); err != nil {
			t.Fatal(err)
		}
	}
	boxLine = testPairingLine(t, "box", testHostKey("box", "1"))
	addTestPairing(t, mac, boxLine)
	addTestPairing(t, box, testPairingLine(t, "mac", testHostKey("mac", "1")))
	return mac, box, boxLine
}

// acceptZap runs the amq-zap server handshake of root with peer against a
// client that has the identity of peerRoot.
func acceptZap(t *testing.T, root, peer, peerRoot string) error {
	t.Helper()
	key, err := bridge.LoadIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	server, err := xferv3.StaticFromSeed(key.Private.Seed())
	if err != nil {
		t.Fatal(err)
	}
	peerKey, err := bridge.LoadIdentity(peerRoot)
	if err != nil {
		t.Fatal(err)
	}
	client, err := xferv3.StaticFromSeed(peerKey.Private.Seed())
	if err != nil {
		t.Fatal(err)
	}
	left, right := net.Pipe()
	defer func() { _ = left.Close() }()
	dialed := make(chan error, 1)
	go func() {
		_, err := xferv3.Dial(left, client, server.Public(), rand.Reader)
		dialed <- err
	}()
	_, _, acceptErr := zapwire.Accept(context.Background(), root, peer, right)
	_ = right.Close()
	if err := <-dialed; acceptErr == nil && err != nil {
		t.Fatalf("client handshake: %v", err)
	}
	return acceptErr
}

func TestOnePairingServesTheMailExchangeAndAmqZap(t *testing.T) {
	mac, box, boxLine := pairedTestRoots(t)
	if err := xferv3.WithPairing(mac, boxLine.Host, func(p xferv3.Pairing) error {
		prefix := strings.ToLower(base32.StdEncoding.EncodeToString(p.Digest[:]))[:xferv3.FingerprintLen]
		if prefix != boxLine.Fingerprint() || p.Host != boxLine.Host || p.Generation != "1" || p.X25519 != boxLine.X25519 ||
			!slices.Equal(p.SigningKey, testHostKey("box", "1").Public()) || len(p.AllowIn) != 1 || p.AllowIn[0].String() != "codex" {
			t.Errorf("pairing = %+v", p)
		}
		_, free, err := lock.TryExclusive(filepath.Join(mac, "bridge", "pairing", "box.lock"))
		if free {
			t.Error("the pairing lock is free while its caller works")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	exchangeTestMail(t, mac, box)
	if err := acceptZap(t, mac, "box", box); err != nil {
		t.Fatalf("amq-zap: %v", err)
	}
}

func TestHalfPairingIsRefusedWithARepairThatWorks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	transport := filepath.Join(t.TempDir(), "transport")
	if err := os.WriteFile(transport, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ missing, file string }{
		{"trusted signing key", "trusted/box"},
		{"peer file", "peers/box.json"},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			mac, box, boxLine := pairedTestRoots(t)
			if err := os.Remove(filepath.Join(mac, "bridge", filepath.FromSlash(tc.file))); err != nil {
				t.Fatal(err)
			}
			dial, err := bridge.NewDialConfig(mac, "box", "/srv/amq", "/opt/amq/amq-bridge", []string{transport}, 5*time.Second, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bridge.SaveDialConfig(dial); err != nil {
				t.Fatal(err)
			}
			want := "the pairing with box has no " + tc.missing + "; run amq-bridge peer add --replace "
			for name, exchange := range map[string]func() error{
				"sync --stdio": func() error { return runSync([]string{"--root", mac, "--peer", "box", "--stdio"}) },
				// Review finding: both dials started the transport and then
				// reported only "signal: killed".
				"sync --dial": func() error { return runSync([]string{"--root", mac, "--peer", "box", "--dial"}) },
				"up":          func() error { return runScheduledDialExchange(context.Background(), mac, "box", dial) },
			} {
				err := exchange()
				var half *xferv3.HalfPairingError
				if !errors.As(err, &half) || !strings.Contains(err.Error(), want) {
					t.Errorf("%s = %v, want %q", name, err, want)
				}
			}
			if err := acceptZap(t, mac, "box", box); err == nil || !strings.HasPrefix(err.Error(), "PEER_NOT_PINNED: "+want) {
				t.Errorf("amq-zap = %v, want PEER_NOT_PINNED and %q", err, want)
			}
			addTestPairing(t, mac, boxLine, "--replace")
			if err := acceptZap(t, mac, "box", box); err != nil {
				t.Errorf("after the repair: %v", err)
			}
		})
	}
}

func exchangeTestMail(t *testing.T, mac, box string) {
	t.Helper()
	left, right := net.Pipe()
	listened := make(chan error, 1)
	go func() { listened <- syncStdio(box, "mac", false, right, right) }()
	if err := syncStdio(mac, "box", true, left, left); err != nil {
		t.Fatalf("mail exchange: %v", err)
	}
	_ = left.Close()
	if err := <-listened; err != nil {
		t.Fatalf("mail exchange, other host: %v", err)
	}
}

// Review of aqpf: setup must identify an agent before suggesting a root
// change, and allow must reject managed pins even when AM_ME is absent.
func TestLinkOwnerPins(t *testing.T) {
	clearPutPin(t)
	clearAgentSession(t)
	t.Run("setup in a seat", func(t *testing.T) {
		t.Setenv("AM_ME", "codex")
		t.Setenv("AM_ROOT", t.TempDir())
		if err := setupTerminal(); err == nil || !strings.Contains(err.Error(), "outside an agent session") {
			t.Fatalf("setup refusal: %v", err)
		}
	})
	t.Run("allow with managed pins", func(t *testing.T) {
		_, box, _ := pairedTestRoots(t)
		t.Setenv("AM_BASE_ROOT", box)
		if _, err := allowLinkRecipients(box, "mac", []string{"codex"}); err == nil || !strings.Contains(err.Error(), "managed session pins") {
			t.Fatalf("allow refusal: %v", err)
		}
	})
}

func TestLinkAllowDeliversWaitingMail(t *testing.T) {
	clearPutPin(t)
	clearAgentSession(t)
	mac, box, _ := pairedTestRoots(t)
	if err := fsq.EnsureAgentDirs(box, "writer"); err != nil {
		t.Fatal(err)
	}
	// Review of aqpf: an incomplete pairing hid every healthy peer.
	storeTestPeer(t, box, "broken", testHostKey("broken", "1"))
	if _, err := allowLinkRecipients(box, "unknown", []string{"writer"}); err == nil || !strings.Contains(err.Error(), "paired hosts: mac") {
		t.Fatalf("unknown host: %v", err)
	}
	dest, err := xferv3.ParseDest("box/writer")
	if err != nil {
		t.Fatal(err)
	}
	cfg := bridge.EnqueueConfig{Root: mac, SourceHost: "mac", SourceHandle: "codex"}
	if err := putPinned(cfg, dest, testPutMessage(t, "waiting", "codex", dest.Alias())); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		exchangeTestMail(t, mac, box)
		status, err := xferv3.CollectStatus(mac)
		if err != nil || len(status.Owed) != 1 || status.Owed[0].Reason != xferv3.ReasonACL {
			t.Fatalf("mail should wait for access: %+v, %v", status.Owed, err)
		}
		for range 2 {
			got, err := allowLinkRecipients(box, "mac", []string{"writer"})
			if err != nil || got != "codex,writer" {
				t.Fatalf("allow: %q, %v", got, err)
			}
		}
		time.Sleep(time.Until(status.Owed[0].Next))
		exchangeTestMail(t, mac, box)
		files, err := os.ReadDir(fsq.AgentInboxNew(box, "writer"))
		if err != nil || len(files) != 1 {
			t.Fatalf("mail after retry: %v, %v", files, err)
		}
	})
}
