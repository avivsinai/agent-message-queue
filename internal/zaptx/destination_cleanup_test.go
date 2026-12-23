//go:build darwin || linux

package zaptx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func TestActivateReturnRemovesConsumedCopies(t *testing.T) {
	root := t.TempDir()
	control := filepath.Join(t.TempDir(), "control")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(root, control, "demo", "a"); err != nil {
		t.Fatal(err)
	}
	firstTx := strings.Repeat("1", 32)
	first := Begin{Env: "demo", Role: Source, SrcSlot: "a", DstSlot: "b", Peer: "peer", Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	hello := Hello{Proto: 1, Tx: firstTx, Env: first.Env, Role: Destination, SrcSlot: first.SrcSlot, DstSlot: first.DstSlot, Epoch: first.Epoch, Predecessor: first.Predecessor, Nonce: first.Nonce}
	if err := Start(root, first.Peer, hello, func(*fsq.DeliveryRoot) (Slot, History, error) {
		return Slot{Env: first.Env, Local: first.local(), Remote: first.remote(), Peer: first.Peer, Role: Source}, History{GrantHash: first.Predecessor}, nil
	}); err != nil {
		t.Fatal(err)
	}
	prepared := Prepared{Tx: firstTx, Digest: strings.Repeat("d", 64), Nonce: strings.Repeat("3", 32)}
	gate, marker, err := zapgate.Status(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []Record{
		{Phase: "fenced"},
		{Phase: "sealed", Digest: prepared.Digest},
		{Phase: "prepared", Digest: prepared.Digest, Nonce: prepared.Nonce},
		{Phase: "granted", GrantHash: GrantDigest(firstTx, first, prepared)},
		{Phase: "acked"},
	} {
		if err := Append(root, firstTx, record); err != nil {
			t.Fatal(err)
		}
		if record.Phase == "fenced" {
			if err := FenceSource(marker, firstTx, gate); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := FinishSource(root, firstTx); err != nil {
		t.Fatal(err)
	}
	// A newer acknowledged source move must not hide the return's predecessor,
	// regardless of map iteration order in the journal index.
	newerTx := strings.Repeat("7", 32)
	newer := Begin{Env: "demo", Role: Source, SrcSlot: "a", DstSlot: "b", Peer: "peer", Epoch: 2, Predecessor: GrantDigest(firstTx, first, prepared), Nonce: strings.Repeat("8", 32)}
	newerHello := Hello{Proto: 1, Tx: newerTx, Env: newer.Env, Role: Destination, SrcSlot: newer.SrcSlot, DstSlot: newer.DstSlot, Epoch: newer.Epoch, Predecessor: newer.Predecessor, Nonce: newer.Nonce}
	if err := Start(root, newer.Peer, newerHello, func(*fsq.DeliveryRoot) (Slot, History, error) {
		return Slot{Env: newer.Env, Local: newer.local(), Remote: newer.remote(), Peer: newer.Peer, Role: Source}, History{Epoch: first.Epoch, GrantHash: newer.Predecessor}, nil
	}); err != nil {
		t.Fatal(err)
	}
	gate, marker, err = zapgate.Status(root)
	if err != nil {
		t.Fatal(err)
	}
	newerPrepared := Prepared{Tx: newerTx, Digest: strings.Repeat("a", 64), Nonce: strings.Repeat("9", 32)}
	for _, record := range []Record{
		{Phase: "fenced"},
		{Phase: "sealed", Digest: newerPrepared.Digest},
		{Phase: "prepared", Digest: newerPrepared.Digest, Nonce: newerPrepared.Nonce},
		{Phase: "granted", GrantHash: GrantDigest(newerTx, newer, newerPrepared)},
		{Phase: "acked"},
	} {
		if err := Append(root, newerTx, record); err != nil {
			t.Fatal(err)
		}
		if record.Phase == "fenced" {
			if err := FenceSource(marker, newerTx, gate); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := FinishSource(root, newerTx); err != nil {
		t.Fatal(err)
	}
	seal := filepath.Join(control, "seal-"+firstTx)
	unrelated := filepath.Join(control, "seal-"+strings.Repeat("f", 32))
	received := filepath.Join(control, "receive-"+strings.Repeat("4", 32))
	for _, dir := range []string{seal, unrelated, received} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	returnTx := strings.Repeat("4", 32)
	history, err := NextHistory(root)
	if err != nil {
		t.Fatal(err)
	}
	returnBegin := Begin{Env: "demo", Role: Destination, SrcSlot: "b", DstSlot: "a", Peer: "peer", Epoch: 3, Predecessor: history.GrantHash, Nonce: strings.Repeat("5", 32)}
	returnHello := Hello{Proto: 1, Tx: returnTx, Env: returnBegin.Env, Role: Source, SrcSlot: returnBegin.SrcSlot, DstSlot: returnBegin.DstSlot, Epoch: returnBegin.Epoch, Predecessor: returnBegin.Predecessor, Nonce: returnBegin.Nonce}
	if err := Start(root, returnBegin.Peer, returnHello, func(*fsq.DeliveryRoot) (Slot, History, error) {
		return Slot{Env: returnBegin.Env, Local: first.local(), Remote: returnBegin.SrcSlot, Peer: returnBegin.Peer, Role: Destination}, History{Epoch: newer.Epoch, GrantHash: returnBegin.Predecessor}, nil
	}); err != nil {
		t.Fatal(err)
	}
	plan := Plan{Version: PlanVersion, Tx: returnTx, Digest: strings.Repeat("e", 64), Nonce: strings.Repeat("6", 32), Epoch: 3, Entries: []PlanEntry{}, Worktrees: []PlanWorktree{}}
	raw, err := MarshalPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(control, "plans"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(control, "plans", returnTx+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	returnPrepared := Prepared{Tx: returnTx, Digest: plan.Digest, Nonce: plan.Nonce}
	for _, record := range []Record{
		{Phase: "prepared", Digest: plan.Digest, Nonce: plan.Nonce, Plan: sha256Hex(raw)},
		{Phase: "granted", GrantHash: GrantDigest(returnTx, returnBegin, returnPrepared)},
	} {
		if err := Append(root, returnTx, record); err != nil {
			t.Fatal(err)
		}
	}
	crash := errors.New("crash after return active record")
	err = Activate(context.Background(), root, returnTx, ActivationOptions{AfterOp: func(kind string, _ int) error {
		if kind == "journal" {
			return crash
		}
		return nil
	}})
	if !errors.Is(err, crash) {
		t.Fatalf("crash injection: %v", err)
	}
	for _, dir := range []string{seal, unrelated, received} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("cleanup happened before gate activation: %v", err)
		}
	}
	if err := Activate(context.Background(), root, returnTx, ActivationOptions{}); err != nil {
		t.Fatal(err)
	}
	// Recreate both copies after gate opening. Each already-active API must
	// finish the removal instead of treating the open gate as cleanup proof.
	for _, dir := range []string{seal, received} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := Activate(context.Background(), root, returnTx, ActivationOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{seal, received} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("active replay left consumed copy %s: %v", dir, err)
		}
	}
	for _, dir := range []string{seal, received} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := RecoverDestination(root, returnTx); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{seal, received} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("recovery left consumed copy %s: %v", dir, err)
		}
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("removed unrelated seal: %v", err)
	}
}
