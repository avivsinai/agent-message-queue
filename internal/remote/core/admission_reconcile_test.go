package core_test

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/fake"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
)

// Seen in CI of unrelated PR #2525: reconcile could reject an in-flight
// admission before the fake bound run_1. A live submit owns its record until admission ends.
func TestReconcileDefersLiveAdmission(t *testing.T) {
	store, now := openStore(t)
	rt := fake.New("fake", "e_1")
	rt.HoldAdmission()
	defer rt.ReleaseAdmission()
	ep := core.New(core.Config{Store: store, Now: now})
	ep.Register(rt)

	const id = "11111111-1111-4111-8111-1111111117b7"
	ready := rt.NotifySubmitReady()
	type answer struct {
		reply any
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		reply, err := ep.Handle(submitCmd(id), core.Source{Host: "local"})
		answered <- answer{reply: reply, err: err}
	}()
	<-ready
	if err := ep.Reconcile(); err != nil {
		t.Fatalf("reconcile during admission: %v", err)
	}
	key := requests.Key{CreatorHost: "local", TargetID: "fake", RequestID: id}
	rec, ok, err := store.Get(key)
	if err != nil || !ok {
		t.Fatalf("read dispatching record: ok=%v err=%v", ok, err)
	}
	if rec.State != protocol.StateDispatching {
		t.Fatalf("reconcile moved live admission to %s/%s, want dispatching", rec.State, rec.Code)
	}
	rt.ReleaseAdmission()
	select {
	case got := <-answered:
		if got.err != nil {
			t.Fatalf("submit: %v", got.err)
		}
		reply := got.reply.(protocol.Reply)
		if reply.Outcome.Code != "" || reply.Snapshot.State != protocol.StateRunning {
			t.Fatalf("submit reply = %+v, want running without refusal", reply)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("admission did not finish")
	}
}

// A dispatching record recovered without its live process has no admission
// owner, so EvidenceNone keeps the existing rejection behavior.
func TestReconcileRejectsRecoveredUnownedDispatch(t *testing.T) {
	store, now := openStore(t)
	ep := core.New(core.Config{Store: store, Now: now})
	ep.Register(fake.New("fake", "e_1"))
	const id = "11111111-1111-4111-8111-1111111117b8"
	rec := &requests.Record{Snapshot: protocol.Snapshot{
		Schema: protocol.SchemaRequest, RequestID: id, CreatorHost: "local",
		TargetID: "fake", Epoch: "e_1", Revision: 1, State: protocol.StateReceived,
		InputDigest: requests.Digest([]byte("x")), NotAfter: protocol.FormatTime(now().Add(2 * time.Minute)),
		ObservedAt: protocol.FormatTime(now()),
	}}
	if err := store.Create(rec); err != nil {
		t.Fatal(err)
	}
	rec.Revision = 2
	rec.State = protocol.StateDispatching
	rec.NativeDispatches = 1
	if err := store.Update(rec); err != nil {
		t.Fatal(err)
	}
	if err := ep.Reconcile(); err != nil {
		t.Fatalf("reconcile recovered dispatch: %v", err)
	}
	got, ok, err := store.Get(requests.Key{CreatorHost: "local", TargetID: "fake", RequestID: id})
	if err != nil || !ok {
		t.Fatalf("read recovered record: ok=%v err=%v", ok, err)
	}
	if got.State != protocol.StateRejected || got.Code != protocol.CodeNativeError {
		t.Fatalf("recovered dispatch = %s/%s, want rejected/native_error", got.State, got.Code)
	}
}
