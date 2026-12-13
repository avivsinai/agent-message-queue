package zaptx

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// A retired consumed transaction is not a reclaim candidate or replay target.
func TestReviewReclaimIgnoresRetiredConsumedTransaction(t *testing.T) {
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(fsq.EnsureRootDirs(root))
	must(zapgate.SlotAdd(root, filepath.Join(t.TempDir(), "control"), "demo", "a"))
	old := strings.Repeat("1", 32)
	h := Hello{Proto: 1, Tx: old, Env: "demo", Role: Destination, SrcSlot: "a", DstSlot: "b", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	must(Start(root, "other", h, func(*fsq.DeliveryRoot) (Slot, History, error) {
		return Slot{Env: "demo", Local: "a", Remote: "b", Peer: "other", Role: Source}, History{GrantHash: h.Predecessor}, nil
	}))
	prepared := Prepared{Tx: old, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32)}
	begin := Begin{Env: "demo", SrcSlot: "a", DstSlot: "b", Peer: "other", Role: Source, Epoch: 1, Predecessor: h.Predecessor, Nonce: h.Nonce}
	must(Append(root, old, Record{Phase: "fenced"}))
	g, marker, err := zapgate.Status(root)
	must(err)
	must(FenceSource(marker, old, g))
	for _, record := range []Record{{Phase: "sealed", Digest: prepared.Digest}, {Phase: "prepared", Digest: prepared.Digest, Nonce: prepared.Nonce}, {Phase: "granted", GrantHash: GrantDigest(old, begin, prepared)}, {Phase: "acked"}} {
		must(Append(root, old, record))
	}
	must(FinishSource(root, old))
	current := strings.Repeat("4", 32)
	incarnation := strings.Repeat("f", 32)
	must(WithReclaimControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		begin := Begin{Env: "demo", SrcSlot: "a", DstSlot: "b", Peer: "other", Role: Source, Epoch: 2, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("5", 32)}
		at := time.Now().UTC()
		if err := writeReviewRecords(c, current, g.Generation, []Record{{Phase: "begin", Begin: &begin, At: at}, {Phase: "fenced", At: at.Add(time.Second)}}); err != nil {
			return err
		}
		evidence, err := InspectReclaimLocked(c, g)
		if err != nil || evidence.Tx != current {
			t.Fatalf("current selection: %+v err=%v", evidence, err)
		}
		if _, _, err := ReclaimLocked(c, g, evidence, incarnation, at, at); err != nil {
			return err
		}
		replay, err := InspectReclaimLocked(c, g)
		if err != nil || !replay.Reclaimed || replay.Tx != current {
			t.Fatalf("retired ack masks replay: %+v err=%v", replay, err)
		}
		return nil
	}))
}

// A retired record cannot exceed the generation recorded by its supersession.
func TestReviewReclaimRejectsRetiredFutureGeneration(t *testing.T) {
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(fsq.EnsureRootDirs(root))
	must(zapgate.SlotAdd(root, filepath.Join(t.TempDir(), "control"), "demo", "a"))
	tx := strings.Repeat("2", 32)
	h := Hello{Proto: 1, Tx: tx, Env: "demo", Role: Destination, SrcSlot: "a", DstSlot: "b", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: tx}
	must(Start(root, "other", h, func(*fsq.DeliveryRoot) (Slot, History, error) {
		return Slot{Env: "demo", Local: "a", Remote: "b", Peer: "other", Role: Source}, History{GrantHash: h.Predecessor}, nil
	}))
	must(Append(root, tx, Record{Phase: "fenced"}))
	g, m, err := zapgate.Status(root)
	must(err)
	must(FenceSource(m, tx, g))
	must(WithReclaimControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		evidence, err := InspectReclaimLocked(c, g)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		_, _, err = ReclaimLocked(c, g, evidence, strings.Repeat("f", 32), now, now)
		return err
	}))
	must(WithReclaimControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		if err := rewriteReviewJournal(c, tx, func(e *entry) { e.Generation += 2 }); err != nil {
			return err
		}
		_, err := InspectReclaimLocked(c, g)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("retired future generation accepted: %v", err)
		}
		return nil
	}))
}

func writeReviewRecords(c *fsq.DeliveryRoot, tx string, generation uint64, records []Record) error {
	var raw []byte
	for _, record := range records {
		line, err := json.Marshal(entry{Tx: tx, Generation: generation, Record: record})
		if err != nil {
			return err
		}
		raw = append(raw, append(line, '\n')...)
	}
	_, err := c.WriteFileAtomic("tx", tx+".jsonl", raw, 0600)
	return err
}
