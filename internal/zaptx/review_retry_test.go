package zaptx

import (
	"encoding/json"
	"errors"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An aborted transfer does not consume its epoch.
func TestReviewReclaimAfterAbort(t *testing.T) {
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(fsq.EnsureRootDirs(root))
	must(zapgate.SlotAdd(root, filepath.Join(t.TempDir(), "control"), "demo", "a"))
	start := func(tx string) {
		h := Hello{Proto: 1, Tx: tx, Env: "demo", Role: Destination, SrcSlot: "a", DstSlot: "b", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: tx}
		must(Start(root, "other", h, func(*fsq.DeliveryRoot) (Slot, History, error) {
			return Slot{Env: "demo", Local: "a", Remote: "b", Peer: "other", Role: Source}, History{GrantHash: h.Predecessor}, nil
		}))
	}
	old, tx := strings.Repeat("1", 32), strings.Repeat("2", 32)
	start(old)
	must(Append(root, old, Record{Phase: "aborted", Reason: "operator"}))
	start(tx)
	must(Append(root, tx, Record{Phase: "fenced"}))
	g, m, err := zapgate.Status(root)
	must(err)
	must(FenceSource(m, tx, g))
	prepared := Prepared{Tx: tx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("4", 32)}
	begin := Begin{Env: "demo", SrcSlot: "a", DstSlot: "b", Peer: "other", Role: Source, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: tx}
	grant := GrantDigest(tx, begin, prepared)
	must(Append(root, tx, Record{Phase: "sealed", Digest: prepared.Digest}))
	must(Append(root, tx, Record{Phase: "prepared", Digest: prepared.Digest, Nonce: prepared.Nonce}))
	must(Append(root, tx, Record{Phase: "granted", GrantHash: grant}))
	must(WithReclaimControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		ev, err := InspectOwnershipLocked(c, g, root)
		if err != nil || ev.Tx != tx {
			t.Fatalf("fenced retry: want %s got %+v err=%v", tx, ev, err)
		}
		now := time.Now().UTC()
		return zapgate.RecoverBindingLocked(c, m, g, func() (zapgate.Gate, error) {
			_, next, err := RecoverOwnershipLocked(c, g, ev, strings.Repeat("f", 32), now, now, "")
			return next, err
		})
	}))
	if _, err := Read(root, tx); !errors.Is(err, ErrSuperseded) {
		t.Errorf("read retired transfer: %v", err)
	}
	if err := FinishSource(root, tx); !errors.Is(err, ErrSuperseded) {
		t.Errorf("late finish: %v", err)
	}
	if _, err := NextHistory(root); err != nil {
		t.Errorf("history under successor: %v", err)
	}
	successor := strings.Repeat("3", 32)
	must(WithReclaimControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		begin := Begin{Env: "demo", SrcSlot: strings.Repeat("f", 32), DstSlot: "c", Peer: "other", Role: Source, Epoch: 2, Predecessor: grant, Nonce: successor}
		line, err := json.Marshal(entry{Tx: successor, Generation: g.Generation, Record: Record{Phase: "begin", At: time.Now().UTC(), Begin: &begin}})
		if err != nil {
			return err
		}
		if _, err := c.AppendLedgerLine("tx", successor+".jsonl", append(line, '\n')); err != nil {
			return err
		}
		last, err := reclaimLast(c, g)
		if err != nil {
			return err
		}
		evidence := ReclaimEvidence{Tx: last.tx, Reclaimed: last.phase == "superseded"}
		if evidence.Tx != successor || evidence.Reclaimed {
			t.Fatalf("successor work hidden by historical reclaim: %+v", evidence)
		}
		return nil
	}))
}
