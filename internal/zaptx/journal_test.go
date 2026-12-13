//go:build darwin || linux

package zaptx

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func TestTransferJournal(t *testing.T) {
	tx := strings.Repeat("1", 32)
	b := Begin{Env: "demo", Role: Source, SrcSlot: "a", DstSlot: "b", Peer: "other", Epoch: 1, Predecessor: strings.Repeat("a", 64), Nonce: strings.Repeat("2", 32)}
	p := Prepared{Tx: tx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32)}
	fenced := Record{Phase: "fenced"}
	sealed := Record{Phase: "sealed", Digest: p.Digest}
	prepared := Record{Phase: "prepared", Digest: p.Digest, Nonce: p.Nonce}
	granted := Record{Phase: "granted", GrantHash: GrantDigest(tx, b, p)}
	aborted := Record{Phase: "aborted", Reason: "operator"}
	active := Record{Phase: "active", Epoch: 1}
	acked := Record{Phase: "acked"}
	// Check every transition without consulting the filesystem. Replaying
	// a persisted step is handled separately by Append.
	for _, role := range []string{Source, Destination} {
		local := b
		local.Role = role
		begin := Record{Phase: "begin", Begin: &local}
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
	}{
		{"source", Source, []Record{fenced, sealed, prepared, granted, acked}, "acked"},
		{"destination", Destination, []Record{prepared, granted, active}, "active"},
		{"abort", Source, []Record{fenced, sealed, prepared, aborted}, "aborted"},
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
			must(fsq.EnsureRootDirs(root))
			must(zapgate.SlotAdd(root, control, local.Env, local.local()))
			g, _, err := zapgate.Status(root)
			must(err)
			g.State, g.Reason = zapgate.StateClosed, zapgate.ReasonTransferFence
			must(zapgate.WriteGate(control, g))
			authority := func(*fsq.DeliveryRoot) (Slot, History, error) {
				return Slot{Env: local.Env, Local: local.local(), Remote: local.remote(), Peer: local.Peer, Role: local.Role}, History{GrantHash: local.Predecessor}, nil
			}
			h := Hello{Proto: 1, Tx: tx, Env: b.Env, SrcSlot: b.SrcSlot, DstSlot: b.DstSlot, Role: opposite(local.Role), Epoch: b.Epoch, Predecessor: b.Predecessor, Nonce: b.Nonce}
			must(Start(root, local.Peer, h, authority))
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
				must(Append(root, tx, step))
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
			if tc.final == "active" {
				opened, _, err := zapgate.Status(root)
				must(err)
				opened.State, opened.Reason = zapgate.StateOpen, ""
				opened.Generation++
				must(zapgate.WriteGate(control, opened))
			}
			must(AuthorizeHello(root, local.Peer, h, wireSlot))
			after, err := os.ReadFile(path)
			must(err)
			if string(before) != string(after) {
				t.Fatal("replay appended a duplicate")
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
