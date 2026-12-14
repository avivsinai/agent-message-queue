package core_test

import (
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/fake"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
)

type lostLookupAttachment struct {
	*fake.Runtime
	mu   sync.Mutex
	lost bool
}

func (a *lostLookupAttachment) Lookup(key requests.Key, epoch string) (core.Evidence, error) {
	a.mu.Lock()
	lost := a.lost
	a.mu.Unlock()
	if lost {
		return core.Evidence{}, nil
	}
	return a.Runtime.Lookup(key, epoch)
}

func (a *lostLookupAttachment) setLost() {
	a.mu.Lock()
	a.lost = true
	a.mu.Unlock()
}

type lostResolverAttachment struct{ *lostLookupAttachment }

func (a *lostResolverAttachment) ResolvedInteraction(_ requests.Key, _, id string) (protocol.Resolution, bool) {
	return protocol.Resolution{InteractionID: id, Outcome: protocol.ResolutionElsewhere}, true
}

func seedRevisionSweepRecord(t *testing.T, store *requests.Store, now func() time.Time, target, id string) {
	t.Helper()
	rec := &requests.Record{Snapshot: protocol.Snapshot{
		Schema: protocol.SchemaRequest, RequestID: id, CreatorHost: "local",
		TargetID: target, Epoch: "e_1", Revision: 1, State: protocol.StateReceived,
		InputDigest: "blocker", NotAfter: protocol.FormatTime(now().Add(time.Hour)), ObservedAt: protocol.FormatTime(now()),
	}}
	if err := store.Create(rec); err != nil {
		t.Fatalf("seed sweep record: %v", err)
	}
	rec.Revision = 2
	rec.State = protocol.StateDispatching
	rec.NativeDispatches = 1
	if err := store.Update(rec); err != nil {
		t.Fatalf("dispatch sweep record: %v", err)
	}
}

func revisionRecord(t *testing.T, store *requests.Store, id string) *requests.Record {
	t.Helper()
	rec, ok, err := store.Get(requests.Key{CreatorHost: "local", TargetID: "fake", RequestID: id})
	if err != nil || !ok {
		t.Fatalf("read record: ok=%v err=%v", ok, err)
	}
	return rec
}

// Regression: reconcile's own interaction commit must not invalidate the evidence it already read.
func TestReconcileNegativeEvidenceUsesPreInteractionRevision(t *testing.T) {
	store, now := openStore(t)
	la := &lostLookupAttachment{Runtime: fake.New("fake", "e_1")}
	ep := core.New(core.Config{Store: store, Now: now})
	ep.Register(&lostResolverAttachment{lostLookupAttachment: la})
	const id = "11111111-1111-4111-8111-1111111117c4"
	if reply, err := ep.Handle(submitCmd(id), core.Source{Host: "local"}); err != nil || reply.(protocol.Reply).Snapshot.State != protocol.StateRunning {
		t.Fatalf("submit = %+v, %v", reply, err)
	}
	la.Question(id, "q1", []string{"yes", "no"})
	la.setLost()
	if err := ep.Reconcile(); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if rec := revisionRecord(t, store, id); rec.State != protocol.StateRejected || rec.Code != protocol.CodeNativeError {
		t.Fatalf("first pass = %s/%s, want rejected/native_error", rec.State, rec.Code)
	}
}

// Regression: negative evidence belongs to the current durable revision at lookup, not the sweep copy.
func TestReconcileNegativeEvidenceReadsCurrentRevisionAtLookup(t *testing.T) {
	store, now := openStore(t)
	ep := core.New(core.Config{Store: store, Now: now})
	blocker := &gatedLookupAttachment{Runtime: fake.New("aaa-blocker", "e_1"), read: make(chan struct{}), release: make(chan struct{})}
	ep.Register(blocker)
	var unblock sync.Once
	defer unblock.Do(func() { close(blocker.release) })
	seedRevisionSweepRecord(t, store, now, "aaa-blocker", "11111111-1111-4111-8111-1111111117c5")
	la := &lostLookupAttachment{Runtime: fake.New("fake", "e_1")}
	ep.Register(la)
	const id = "11111111-1111-4111-8111-1111111117c6"
	if reply, err := ep.Handle(submitCmd(id), core.Source{Host: "local"}); err != nil || reply.(protocol.Reply).Snapshot.State != protocol.StateRunning {
		t.Fatalf("submit = %+v, %v", reply, err)
	}
	reconciled := make(chan error, 1)
	go func() { reconciled <- ep.Reconcile() }()
	<-blocker.read
	la.Question(id, "q1", []string{"yes"})
	la.setLost()
	unblock.Do(func() { close(blocker.release) })
	select {
	case err := <-reconciled:
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reconcile did not finish")
	}
	if rec := revisionRecord(t, store, id); rec.State != protocol.StateRejected || rec.Code != protocol.CodeNativeError {
		t.Fatalf("first pass = %s/%s, want rejected/native_error", rec.State, rec.Code)
	}
}

// Regression: lookup-time ownership covers a crash after native admission without a revision bump.
func TestReconcileDefersCrashAfterNativeDuringLookup(t *testing.T) {
	store, now := openStore(t)
	rt := &gatedLookupAttachment{Runtime: fake.New("fake", "e_1"), read: make(chan struct{}), release: make(chan struct{})}
	rt.HoldAdmission()
	defer rt.ReleaseAdmission()
	var unblock sync.Once
	defer unblock.Do(func() { close(rt.release) })
	ep := core.New(core.Config{Store: store, Now: now, Crash: func(point string) error {
		if point == core.PointAfterNative {
			return errors.New("crash after native admission")
		}
		return nil
	}})
	ep.Register(rt)
	const id = "11111111-1111-4111-8111-1111111117c8"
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
	select {
	case got := <-answered:
		if !errors.Is(got.err, core.ErrCrashed) {
			t.Fatalf("submit error = %v, want ErrCrashed", got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("crashing admission did not finish")
	}
	if !rt.HasRun(id) {
		t.Fatal("native admission did not survive the crash")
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
	if rec := revisionRecord(t, store, id); rec.State != protocol.StateDispatching || rec.Code != "" {
		t.Fatalf("crash-owned admission = %s/%s, want dispatching", rec.State, rec.Code)
	}
}

// Regression: lookup-time ownership covers admission whose outcome write fails without a revision bump.
func TestReconcileDefersLookupOwnedAdmissionAfterStorageFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	store, now := openStore(t)
	rt := &gatedLookupAttachment{Runtime: fake.New("fake", "e_1"), read: make(chan struct{}), release: make(chan struct{})}
	rt.HoldAdmission()
	defer rt.ReleaseAdmission()
	var unblock sync.Once
	defer unblock.Do(func() { close(rt.release) })
	ep := core.New(core.Config{Store: store, Now: now})
	ep.Register(rt)
	const id = "11111111-1111-4111-8111-1111111117c7"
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
	dir := recordsDir(t, store, "local")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("make store read-only: %v", err)
	}
	restored := false
	defer func() {
		if !restored {
			_ = os.Chmod(dir, 0o700)
		}
	}()
	rt.ReleaseAdmission()
	reply := waitAdmissionAnswer(t, answered)
	if reply.Snapshot.State != protocol.StateUncertain || reply.Outcome.Code != protocol.CodeAttachmentLost {
		t.Fatalf("unrecorded admission = %+v, want uncertain/attachment_lost", reply)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("restore store: %v", err)
	}
	restored = true
	unblock.Do(func() { close(rt.release) })
	select {
	case err := <-reconciled:
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reconcile did not finish")
	}
	if rec := revisionRecord(t, store, id); rec.State != protocol.StateDispatching || rec.Code != "" {
		t.Fatalf("lookup-owned admission = %s/%s, want dispatching", rec.State, rec.Code)
	}
}
