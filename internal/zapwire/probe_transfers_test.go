package zapwire

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"runtime"

	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func TestProbeTransferValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		page *zaptx.ProbeTransfers
	}{
		{"malformed first entry", &zaptx.ProbeTransfers{Count: 1, Transfers: []zaptx.ProbeTransfer{{ID: "not-a-transfer"}}}},
		{"zero first entry", &zaptx.ProbeTransfers{Count: 1, Transfers: []zaptx.ProbeTransfer{{}}}},
		{"negative count", &zaptx.ProbeTransfers{Count: -1}},
		{"empty continuation", &zaptx.ProbeTransfers{Count: 1, More: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateTransferPage(tc.page, tc.page.Count, ""); err == nil {
				t.Fatal("invalid peer evidence was accepted")
			}
		})
	}
}

func TestProbeExchange(t *testing.T) {
	t.Run("wired destination advertises push", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("slots unavailable on Windows")
		}
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		if err := zapgate.SlotAdd(root, filepath.Join(base, "control"), "test", "remote"); err != nil {
			t.Fatal(err)
		}
		cfg := ServerConfig{
			Root: root, Versions: LocalVersions("test"), Slot: zaptx.Slot{Env: "test", Local: "remote"}, Incarnation: "remote", Peer: "client",
			ProbeReservation: func(zaptx.Probe) (bool, error) { return true, nil },
			AuthorizeHello:   func(string, zaptx.Hello) error { return nil },
			PreflightOffer:   func(zaptx.Offer) error { return nil },
			Offer:            func(zaptx.Offer, io.Reader) error { return nil },
			Prepared:         func() (zaptx.Prepared, error) { return zaptx.Prepared{}, nil },
			Grant:            func(zaptx.Grant) error { return nil },
			Activated:        func(zaptx.Activated) (zaptx.Activated, error) { return zaptx.Activated{}, nil },
			Ack:              func(string) error { return nil }, Abort: func(string) error { return nil },
		}
		peer, _, _ := pullPair(t, &cfg)
		answer, err := peer.Probe(t.Context(), zaptx.Probe{Proto: Protocol, Env: "test", SrcSlot: "source"})
		if err != nil || answer.Versions["zap_push"] != "1" {
			t.Fatalf("probe %v: %v", answer, err)
		}
	})
	t.Run("incompatible tracker", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("slots unavailable on Windows")
		}
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		if err := zapgate.SlotAdd(root, filepath.Join(base, "control"), "test", "remote"); err != nil {
			t.Fatal(err)
		}
		cfg := ServerConfig{
			Root: root, Versions: LocalVersions("test"), Slot: zaptx.Slot{Env: "test", Local: "remote"}, Incarnation: "remote", Peer: "client",
			ProbeReservation: func(zaptx.Probe) (bool, error) { return true, nil },
			TrackerReachable: func(context.Context, string) error {
				return errors.New("TRACKER_SCHEMA_MISMATCH: tracker output and ssh://secret.invalid/repo must stay local")
			},
		}
		peer, _, _ := pullPair(t, &cfg)
		_, err = peer.Probe(t.Context(), zaptx.Probe{Proto: Protocol, Env: "test", SrcSlot: "source", TrackerRemote: "shared"})
		const want = "TRACKER_SCHEMA_MISMATCH: upgrade bd on the destination host"
		if err == nil || err.Error() != want {
			t.Fatalf("probe refusal = %v, want %s", err, want)
		}
	})
	t.Run("unbound destination gives the source a registration command", func(t *testing.T) {
		peer, _, _ := pullPair(t, &ServerConfig{
			Unbound: true, Peer: "client",
			ProbeReservation: func(zaptx.Probe) (bool, error) { return false, nil },
		})
		_, err := peer.Probe(t.Context(), zaptx.Probe{Proto: Protocol, Env: "test", SrcSlot: "source"})
		err = probeError(err, "test", "/remote/queue", "client")
		var refusal *Refusal
		const want = "SLOT_NOT_REGISTERED: run on the destination: amq-zap slot add 'test' --root '/remote/queue' --workspace DIR --control DIR --peer 'client'"
		if !errors.As(err, &refusal) || err.Error() != want {
			t.Fatalf("probe refusal = %v, want %s", err, want)
		}
	})
	t.Run("refusal ends exchange", func(t *testing.T) {
		peer, _, done := pullPair(t, &ServerConfig{})
		_, err := peer.Probe(t.Context(), zaptx.Probe{Proto: Protocol, Env: "test", SrcSlot: "source"})
		if err == nil {
			t.Fatal("unadmitted probe succeeded")
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("server continued after refusal: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("server did not end after refused probe")
		}
	})
}
