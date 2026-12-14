//go:build darwin || linux

package zapslot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func TestReclaimReplayPreservesSurrenderedGate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s := newSlot(t)
	s.Env, s.Incarnation, s.PeerHostID = "demo", strings.Repeat("a", 32), "other"
	must(Add(s))
	root, control := s.Root, s.Control
	g, marker, err := zapgate.Status(root)
	must(err)
	tx := strings.Repeat("1", 32)
	h := zaptx.Hello{Proto: 1, Tx: tx, Env: "demo", SrcSlot: strings.Repeat("a", 32), DstSlot: strings.Repeat("b", 32), Role: zaptx.Destination, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	must(zaptx.Start(root, "other", h, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: "demo", Local: strings.Repeat("a", 32), Remote: strings.Repeat("b", 32), Peer: "other", Role: zaptx.Source}, zaptx.History{GrantHash: h.Predecessor}, nil
	}))
	must(zaptx.Append(root, tx, zaptx.Record{Phase: "fenced"}))
	must(zaptx.FenceSource(marker, tx, g))
	prepared := zaptx.Prepared{Tx: tx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32)}
	must(zaptx.Append(root, tx, zaptx.Record{Phase: "sealed", Digest: prepared.Digest}))
	must(zaptx.Append(root, tx, zaptx.Record{Phase: "prepared", Digest: prepared.Digest, Nonce: prepared.Nonce}))
	begin := zaptx.Begin{Env: "demo", Role: zaptx.Source, SrcSlot: strings.Repeat("a", 32), DstSlot: strings.Repeat("b", 32), Peer: "other", Epoch: 1, Predecessor: h.Predecessor, Nonce: h.Nonce}
	must(zaptx.Append(root, tx, zaptx.Record{Phase: "granted", GrantHash: zaptx.GrantDigest(tx, begin, prepared)}))
	must(zaptx.Append(root, tx, zaptx.Record{Phase: "acked"}))
	must(zaptx.FinishSource(root, tx))
	g, marker, err = zapgate.Status(root)
	must(err)
	if g.Reason != zapgate.ReasonSurrendered {
		t.Fatalf("gate reason %q", g.Reason)
	}
	surrenderedGate := g
	evidence, err := InspectRecovery(root, s.Env, "")
	must(err)
	updated, err := RecoverOwnership(root, s.Env, "", evidence, strings.Repeat("f", 32), time.Now().UTC(), time.Now().UTC())
	must(err)
	oldSlot, err := json.Marshal(s)
	must(err)
	oldMarker, err := json.Marshal(marker)
	must(err)
	must(os.WriteFile(filepath.Join(control, SlotFilename), oldSlot, 0600))
	must(os.WriteFile(zapgate.BindingPath(root), oldMarker, 0600))
	oldGate, err := json.Marshal(surrenderedGate)
	must(err)
	must(os.WriteFile(filepath.Join(control, zapgate.GateName), oldGate, 0600))
	replayedEvidence, err := InspectRecovery(root, s.Env, "")
	must(err)
	if !replayedEvidence.Reclaimed || replayedEvidence.Tx != tx {
		t.Fatalf("expected committed recovery of %s, got %+v", tx, replayedEvidence)
	}
	_, err = RecoverOwnership(root, s.Env, "", replayedEvidence, "", time.Time{}, time.Time{})
	must(err)
	g, marker, err = zapgate.Status(root)
	must(err)
	if g.Reason != zapgate.ReasonRecovery || g.Incarnation != updated.Incarnation || marker.Incarnation != updated.Incarnation {
		t.Fatalf("replayed gate=%+v marker=%+v", g, marker)
	}
}
