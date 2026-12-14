package core_test

import (
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/fake"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
)

type gatedLookupAttachment struct {
	*fake.Runtime
	read    chan struct{}
	release chan struct{}
	once    sync.Once
}

func (a *gatedLookupAttachment) Lookup(key requests.Key, epoch string) (core.Evidence, error) {
	ev, err := a.Runtime.Lookup(key, epoch)
	a.once.Do(func() { close(a.read) })
	<-a.release
	return ev, err
}

type admissionAnswer struct {
	reply any
	err   error
}

func waitAdmissionAnswer(t *testing.T, answered <-chan admissionAnswer) protocol.Reply {
	t.Helper()
	select {
	case got := <-answered:
		if got.err != nil {
			t.Fatalf("submit: %v", got.err)
		}
		return got.reply.(protocol.Reply)
	case <-time.After(5 * time.Second):
		t.Fatal("admission did not finish")
		return protocol.Reply{}
	}
}

// Regression: EvidenceNone read before admission ends must not become a later refusal.
func TestReconcileKeepsAdmissionWinningDuringLookup(t *testing.T) {
	store, now := openStore(t)
	rt := &gatedLookupAttachment{Runtime: fake.New("fake", "e_1"), read: make(chan struct{}), release: make(chan struct{})}
	rt.HoldAdmission()
	defer rt.ReleaseAdmission()
	var unblock sync.Once
	defer unblock.Do(func() { close(rt.release) })
	ep := core.New(core.Config{Store: store, Now: now})
	ep.Register(rt)
	const id = "11111111-1111-4111-8111-1111111117b9"
	ready := rt.NotifySubmitReady()
	answered := make(chan admissionAnswer, 1)
	go func() {
		reply, err := ep.Handle(submitCmd(id), core.Source{Host: "local"})
		answered <- admissionAnswer{reply: reply, err: err}
	}()
	<-ready
	reconciled := make(chan error, 1)
	go func() { reconciled <- ep.Reconcile() }()
	<-rt.read
	rt.ReleaseAdmission()
	reply := waitAdmissionAnswer(t, answered)
	if reply.Outcome.Code != "" || reply.Snapshot.State != protocol.StateRunning {
		t.Fatalf("admission reply = %+v, want running", reply)
	}
	unblock.Do(func() { close(rt.release) })
	select {
	case err := <-reconciled:
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reconcile did not finish")
	}
	rec, ok, err := store.Get(requests.Key{CreatorHost: "local", TargetID: "fake", RequestID: id})
	if err != nil || !ok {
		t.Fatalf("read record: ok=%v err=%v", ok, err)
	}
	if rec.State != protocol.StateRunning || rec.Code != "" {
		t.Fatalf("stale lookup changed live admission to %s/%s", rec.State, rec.Code)
	}
}

type busyOnceAttachment struct {
	*fake.Runtime
	mu   sync.Mutex
	busy bool
}

func (a *busyOnceAttachment) Submit(req core.BoundRequest) (core.Admission, error) {
	a.mu.Lock()
	if !a.busy {
		a.busy = true
		a.mu.Unlock()
		return core.Admission{Code: protocol.CodeBusy, NothingSent: true}, nil
	}
	a.mu.Unlock()
	return a.Runtime.Submit(req)
}

// Regression: one admission ending must not clear a newer admission's ownership.
func TestOverlappingAdmissionsKeepOwnership(t *testing.T) {
	store, now := openStore(t)
	rt := &busyOnceAttachment{Runtime: fake.New("fake", "e_1")}
	ep := core.New(core.Config{Store: store, Now: now})
	ep.Register(rt)
	publishStarted := make(chan struct{})
	publishRelease := make(chan struct{})
	var publishOnce, releaseOnce sync.Once
	ep.SetPublish(func(protocol.Snapshot, map[string]string) error {
		publishOnce.Do(func() { close(publishStarted) })
		<-publishRelease
		return nil
	})
	defer releaseOnce.Do(func() { close(publishRelease) })
	const id = "11111111-1111-4111-8111-1111111117c0"
	first := make(chan admissionAnswer, 1)
	go func() {
		reply, err := ep.Handle(submitCmd(id), core.Source{Host: "local"})
		first <- admissionAnswer{reply: reply, err: err}
	}()
	<-publishStarted

	rt.HoldAdmission()
	defer rt.ReleaseAdmission()
	ready := rt.NotifySubmitReady()
	second := make(chan admissionAnswer, 1)
	go func() {
		reply, err := ep.Handle(submitCmd(id), core.Source{Host: "local"})
		second <- admissionAnswer{reply: reply, err: err}
	}()
	<-ready
	releaseOnce.Do(func() { close(publishRelease) })
	if reply := waitAdmissionAnswer(t, first); reply.Outcome.Code != protocol.CodeBusy {
		t.Fatalf("first reply = %+v, want busy", reply)
	}
	if err := ep.Reconcile(); err != nil {
		t.Fatalf("reconcile during newer admission: %v", err)
	}
	rec, ok, err := store.Get(requests.Key{CreatorHost: "local", TargetID: "fake", RequestID: id})
	if err != nil || !ok {
		t.Fatalf("read record: ok=%v err=%v", ok, err)
	}
	if rec.State != protocol.StateDispatching {
		t.Fatalf("older admission ending let reconcile move newer admission to %s/%s", rec.State, rec.Code)
	}
	rt.ReleaseAdmission()
	if reply := waitAdmissionAnswer(t, second); reply.Outcome.Code != "" || reply.Snapshot.State != protocol.StateRunning {
		t.Fatalf("second reply = %+v, want running", reply)
	}
}
