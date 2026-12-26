//go:build darwin || linux

package zaptx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func TestTransferJournal(t *testing.T) {
	tx := strings.Repeat("1", 32)
	b := Begin{Env: "demo", Role: Source, SrcSlot: "a", DstSlot: "b", Peer: "other", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	artifacts := []Artifact{{Name: "root", SHA256: strings.Repeat("d", 64)}, {Name: "repo-0", SHA256: strings.Repeat("e", 64), RepoID: "project", Worktrees: []WorktreeBinding{{EntryID: "123456789abc", Path: "trees/main"}}}}
	manifest, err := json.Marshal(artifacts)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(manifest)
	p := Prepared{Tx: tx, Digest: hex.EncodeToString(sum[:]), Nonce: strings.Repeat("3", 32)}
	fenced := Record{Phase: "fenced"}
	sealed := Record{Phase: "sealed", Digest: p.Digest}
	prepared := Record{Phase: "prepared", Digest: p.Digest, Nonce: p.Nonce}
	granted := Record{Phase: "granted", GrantHash: GrantDigest(tx, b, p)}
	aborted := Record{Phase: "aborted", Reason: "operator"}
	active := Record{Phase: "active", Epoch: 1, At: time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)}
	acked := Record{Phase: "acked"}
	// Check every transition without consulting the filesystem. Replaying
	// a persisted step is handled separately by Append.
	for _, role := range []string{Source, Destination} {
		local := b
		local.Role = role
		begin := Record{Phase: "begin", Begin: &local}
		prepared := prepared
		if role == Destination {
			begin.Prior = &zapgate.Gate{Env: local.Env, Incarnation: local.local(), State: zapgate.StateOpen}
			prepared.Plan = strings.Repeat("e", 64)
		}
		legal := map[string][]Record{
			"": {begin}, "begin": {fenced, aborted}, "fenced": {sealed, aborted},
			"sealed": {prepared, aborted}, "prepared": {granted, aborted}, "granted": {acked},
		}
		if role == Destination {
			legal["begin"] = []Record{prepared, aborted}
			legal["granted"] = []Record{active}
		}
		s := state{tx: tx}
		for {
			next := legal[s.phase]
			for _, r := range []Record{begin, fenced, sealed, prepared, granted, active, acked, aborted} {
				probe := s
				err := probe.advance(r)
				if (err == nil) != slices.Contains(next, r) {
					t.Fatalf("%s: %s to %s: %v", role, s.phase, r.Phase, err)
				}
			}
			if len(next) == 0 {
				break
			}
			if err := s.advance(next[0]); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name, role string
		steps      []Record
		final      string
		epoch      uint64
	}{
		{"source", Source, []Record{fenced, sealed, prepared, granted, acked}, "acked", 1},
		{"destination", Destination, []Record{prepared, granted, active}, "active", 1},
		{"abort", Source, []Record{fenced, sealed, prepared, aborted}, "aborted", 1},
		{"abort first import", Destination, []Record{aborted}, "aborted", 1},
		// Review (agent-message-queue-nmjr): a replacement slot refused each push
		// after a cancelled one.
		{"abort first import after a reclaim", Destination, []Record{aborted}, "aborted", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			root := t.TempDir()
			control := filepath.Join(t.TempDir(), "control")
			local := b
			local.Role = tc.role
			if local.Epoch = tc.epoch; local.Epoch > 1 {
				local.Predecessor = strings.Repeat("a", 64)
			}
			must(fsq.EnsureRootDirs(root))
			must(zapgate.SlotAdd(root, control, local.Env, local.local()))
			g, marker, err := zapgate.Status(root)
			must(err)

			authority := func(*fsq.DeliveryRoot) (Slot, History, error) {
				return Slot{Env: local.Env, Local: local.local(), Remote: local.remote(), Peer: local.Peer, Role: local.Role}, History{Epoch: local.Epoch - 1, GrantHash: local.Predecessor}, nil
			}
			h := Hello{Proto: 1, Tx: tx, Env: b.Env, SrcSlot: b.SrcSlot, DstSlot: b.DstSlot, Role: opposite(local.Role), Epoch: local.Epoch, Predecessor: local.Predecessor, Nonce: b.Nonce}
			must(Start(root, local.Peer, h, authority))
			checkLineage := func(want *SourceSeal) {
				t.Helper()
				must(zapgate.WithTransferFamily(root, func(_, c *fsq.DeliveryRoot, _ zapgate.Marker, gate zapgate.Gate) error {
					begin, seal, err := PrepareLineageLocked(c, gate, h.Tx)
					if err != nil {
						return err
					}
					if begin.Epoch != h.Epoch || !reflect.DeepEqual(seal, want) {
						t.Fatalf("prepare lineage: begin=%+v seal=%+v want=%+v", begin, seal, want)
					}
					return nil
				}))
			}
			if tc.role == Destination {
				checkLineage(nil)
			}
			wireSlot := Slot{Env: local.Env, Local: local.local(), Remote: local.remote(), Peer: local.Peer, Role: local.Role}
			must(AuthorizeHello(root, local.Peer, h, wireSlot))
			other := h
			other.Tx = strings.Repeat("4", 32)
			if err := Start(root, local.Peer, other, authority); !errors.Is(err, ErrBusy) {
				t.Fatalf("concurrent transfer: %v", err)
			}
			changed := h
			changed.Nonce = strings.Repeat("5", 32)
			if err := Start(root, local.Peer, changed, authority); !errors.Is(err, ErrConflict) {
				t.Fatalf("reused tx: %v", err)
			}
			for _, step := range tc.steps {
				if tc.role == Destination && step.Phase == "prepared" {
					step.Plan = strings.Repeat("e", 64)
				}
				must(Append(root, tx, step))
				if step.Phase == "fenced" {
					must(FenceSource(marker, tx, g))
				}
			}
			v, err := Read(root, tx)
			must(err)
			if v.Phase != tc.final || v.CanAbort() || v.Next != "inspect" {
				t.Fatalf("final: %+v", v)
			}
			path := filepath.Join(control, "tx", tx+".jsonl")
			before, err := os.ReadFile(path)
			must(err)
			if err := Start(root, local.Peer, other, authority); !errors.Is(err, ErrBusy) {
				t.Fatalf("unreconciled fence: %v", err)
			}
			must(Start(root, local.Peer, h, authority))
			must(AuthorizeHello(root, local.Peer, h, wireSlot))
			after, err := os.ReadFile(path)
			must(err)
			if string(before) != string(after) {
				t.Fatal("replay appended a duplicate")
			}
			if tc.role == Destination {
				must(RecoverDestination(root, tx))
				opened, _, err := zapgate.Status(root)
				must(err)
				if opened.State != zapgate.StateOpen || opened.Reason != "" {
					t.Fatal(opened)
				}
				if tc.final == "aborted" && opened.GrantHash != "" {
					t.Fatal(opened)
				}
				if tc.final == "active" && (opened.GrantHash != granted.GrantHash || v.Plan != strings.Repeat("e", 64)) {
					t.Fatal(opened, v)
				}
				must(AuthorizeHello(root, local.Peer, h, wireSlot))
			}
			start, ok, err := TenureStart(root)
			must(err)
			if ok != (tc.final == "active") || ok && !start.Equal(active.At) {
				t.Fatalf("tenure after %s: %v, %v", tc.final, start, ok)
			}
			if tc.role == Source {
				must(FinishSource(root, tx))
				final, _, err := zapgate.Status(root)
				must(err)
				if tc.final == "acked" && (final.State != zapgate.StateClosed || final.Reason != zapgate.ReasonSurrendered) || tc.final == "aborted" && (final.State != zapgate.StateOpen || final.Reason != "") {
					t.Fatalf("gate after %s: %+v", tc.final, final)
				}
				if tc.final == "acked" {
					// The initial source has surrendered but has never activated.
					observed, err := Observe(marker, final)
					must(err)
					if !observed.Surrendered || observed.Activated {
						t.Fatal(observed)
					}
					h.Tx = other.Tx
					h.Role = Source
					h.SrcSlot, h.DstSlot = h.DstSlot, h.SrcSlot
					h.Epoch, h.Predecessor = 2, granted.GrantHash
					must(Start(root, local.Peer, h, func(*fsq.DeliveryRoot) (Slot, History, error) {
						return Slot{Env: h.Env, Local: h.DstSlot, Remote: h.SrcSlot, Peer: local.Peer, Role: Destination}, History{Epoch: 1, GrantHash: h.Predecessor}, nil
					}))
					dir := filepath.Join(control, "seal-"+tx)
					must(os.Mkdir(dir, 0700))
					must(os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0600))
					checkLineage(&SourceSeal{Tx: tx, Digest: p.Digest, Artifacts: artifacts})
					// Review: even a digest-matched descriptor must not escape the workspace.
					unsafe := append([]Artifact(nil), artifacts...)
					unsafe[1].Worktrees = []WorktreeBinding{{EntryID: "123456789abc", Path: "../main"}}
					if ValidateArtifacts(unsafe) == nil {
						t.Fatal("accepted parent traversal in return manifest")
					}
					must(Append(root, h.Tx, aborted))
					must(RecoverDestination(root, h.Tx))
					restored, _, err := zapgate.Status(root)
					must(err)
					if restored.State != final.State || restored.Reason != final.Reason || restored.Generation <= final.Generation {
						t.Fatal(restored)
					}
				}
			}
			if tc.final == "aborted" {
				// Review (agent-message-queue-b250): a first push to another computer
				// after a cancelled one made the complete history unreadable.
				next := other
				next.Nonce = strings.Repeat("6", 32)
				slot := wireSlot
				slot.Peer = "another"
				history, err := AuthorizedHistory(root, slot.Peer, next, slot)
				must(err)
				must(Start(root, slot.Peer, next, func(*fsq.DeliveryRoot) (Slot, History, error) { return slot, history, nil }))
				if tc.role == Destination {
					h = next
					checkLineage(nil)
				}
				for _, id := range []string{tx, next.Tx} {
					_, err := Read(root, id)
					must(err)
				}
			}
		})
	}
}

func TestAuthorizeHelloReadsJournal(t *testing.T) {
	root := t.TempDir()
	control := filepath.Join(t.TempDir(), "control")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(root, control, "demo", "b"); err != nil {
		t.Fatal(err)
	}
	h := Hello{Proto: 1, Tx: strings.Repeat("1", 32), Env: "demo", Role: Source, SrcSlot: "a", DstSlot: "b", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	_, marker, err := zapgate.Status(root)
	if err != nil {
		t.Fatal(err)
	}
	h.DstSlot = marker.Incarnation
	slot := Slot{Env: h.Env, Local: h.DstSlot, Remote: h.SrcSlot, Peer: "other", Role: Destination}
	if err := AuthorizeHello(root, "other", h, slot); err != nil {
		t.Fatal(err)
	}
	if err := AuthorizeHello(root, "other", h, Slot{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("without reservation: %v", err)
	}
}

func TestAuthorizeTransferHello(t *testing.T) {
	h := Hello{Proto: 1, Tx: strings.Repeat("1", 32), Env: "demo", Role: Source, SrcSlot: "a", DstSlot: "b", Epoch: 2, Predecessor: strings.Repeat("a", 64), Nonce: strings.Repeat("2", 32)}
	slot := Slot{Env: h.Env, Local: "b", Remote: "a", Peer: "other", Role: Destination}
	history := History{Epoch: 1, GrantHash: h.Predecessor}
	if err := Authorize("other", h, slot, history); err != nil {
		t.Fatal(err)
	}
	if err := Authorize("other", h, Slot{}, history); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("without reservation: %v", err)
	}
}
