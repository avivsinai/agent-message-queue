package zapwire

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// The observed tracker diagnostic was lost at both authenticated boundaries.
func TestTrackerSchemaMismatchRefusals(t *testing.T) {
	t.Run("probe", func(t *testing.T) {
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		if err := zapgate.SlotAdd(root, filepath.Join(base, "control"), "test", "remote"); err != nil {
			t.Fatal(err)
		}
		peer, left, done := pullPair(t, &ServerConfig{
			Root: root, Versions: LocalVersions("test"), Slot: zaptx.Slot{Env: "test", Local: "remote"}, Incarnation: "remote", Peer: "client",
			ProbeReservation: func(zaptx.Probe) (bool, error) { return true, nil },
			TrackerReachable: func(context.Context, string) error {
				return errors.New("TRACKER_SCHEMA_MISMATCH: tracker output and ssh://secret.invalid/repo must stay local")
			},
		})
		_, err = peer.Probe(t.Context(), zaptx.Probe{Proto: Protocol, Env: "test", SrcSlot: "source", TrackerRemote: "shared"})
		assertTrackerSchemaMismatch(t, err, "upgrade bd on the destination host")
		_ = left.Close()
		<-done
	})
	t.Run("pull", func(t *testing.T) {
		cfg := pullConfig(pullHello(), nil)
		cfg.AuthorizePull = func(string, zaptx.Pull) (zaptx.Hello, error) {
			return zaptx.Hello{}, errors.New("TRACKER_SCHEMA_MISMATCH: tracker output and ssh://secret.invalid/repo must stay local")
		}
		peer, left, done := pullPair(t, cfg)
		_, err := peer.Pull(t.Context(), zaptx.Pull{Proto: Protocol, Env: "test", DstSlot: "client-inc", Epoch: 1, Versions: cfg.Versions})
		assertTrackerSchemaMismatch(t, err, "upgrade bd on the source host")
		_ = left.Close()
		<-done
	})
}

func assertTrackerSchemaMismatch(t *testing.T, err error, line string) {
	t.Helper()
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != "TRACKER_SCHEMA_MISMATCH" || refusal.Line != line {
		t.Fatalf("refusal = %v, want TRACKER_SCHEMA_MISMATCH: %s", err, line)
	}
	if strings.Contains(err.Error(), "secret.invalid") {
		t.Fatalf("refusal disclosed tracker output: %v", err)
	}
}
