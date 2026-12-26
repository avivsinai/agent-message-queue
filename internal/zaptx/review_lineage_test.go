package zaptx

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// A mixed peer lineage or a future generation is not valid reclaim evidence.
func TestReviewReclaimRejectsInvalidLineage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		peerB string
		gen   uint64
	}{
		{name: "mixed peers", peerB: "peer-b"},
		{name: "future generation", peerB: "peer-a", gen: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := fsq.EnsureRootDirs(root); err != nil {
				t.Fatal(err)
			}
			if err := zapgate.SlotAdd(root, filepath.Join(t.TempDir(), "control"), "demo", "a"); err != nil {
				t.Fatal(err)
			}
			start := func(tx string) {
				h := Hello{Proto: 1, Tx: tx, Env: "demo", Role: Destination, SrcSlot: "a", DstSlot: "b", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: tx}
				if err := Start(root, "peer-a", h, func(*fsq.DeliveryRoot) (Slot, History, error) {
					return Slot{Env: "demo", Local: "a", Remote: "b", Peer: "peer-a", Role: Source}, History{GrantHash: h.Predecessor}, nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			old, current := strings.Repeat("1", 32), strings.Repeat("2", 32)
			start(old)
			if err := Append(root, old, Record{Phase: "aborted", Reason: "operator"}); err != nil {
				t.Fatal(err)
			}
			start(current)
			if err := Append(root, current, Record{Phase: "fenced"}); err != nil {
				t.Fatal(err)
			}
			g, m, err := zapgate.Status(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := FenceSource(m, current, g); err != nil {
				t.Fatal(err)
			}
			if tc.peerB != "peer-a" {
				if err := WithReclaimControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
					// A cancelled transfer binds no peer, so the first one is acknowledged.
					begin := Begin{Env: "demo", SrcSlot: "a", DstSlot: "b", Peer: "peer-a", Role: Source, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: old}
					p := Prepared{Tx: old, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32)}
					if err := writeReviewRecords(c, old, 0, []Record{{Phase: "begin", Begin: &begin}, {Phase: "fenced"}, {Phase: "sealed", Digest: p.Digest}, {Phase: "prepared", Digest: p.Digest, Nonce: p.Nonce}, {Phase: "granted", GrantHash: GrantDigest(old, begin, p)}, {Phase: "acked"}}); err != nil {
						return err
					}
					return rewriteReviewJournal(c, current, func(e *entry) {
						if e.Begin != nil {
							e.Begin.Peer = tc.peerB
						}
					})
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.gen != 0 {
				if err := WithReclaimControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
					return rewriteReviewJournal(c, current, func(e *entry) { e.Generation += tc.gen })
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := WithReclaimControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
				_, err := InspectReclaimLocked(c, g)
				if !errors.Is(err, ErrConflict) {
					t.Fatalf("invalid lineage accepted: %v", err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func rewriteReviewJournal(c *fsq.DeliveryRoot, tx string, change func(*entry)) error {
	raw, err := c.ReadRegularNoFollow(filepath.Join("tx", tx+".jsonl"))
	if err != nil {
		return err
	}
	var entries []entry
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var e entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return err
		}
		change(&e)
		entries = append(entries, e)
	}
	var rewritten []byte
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		rewritten = append(rewritten, append(line, '\n')...)
	}
	_, err = c.WriteFileAtomic("tx", tx+".jsonl", rewritten, 0600)
	return err
}
