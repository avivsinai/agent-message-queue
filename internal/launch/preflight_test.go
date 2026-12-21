//go:build darwin || linux

package launch

import (
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func refuseUnderLease(root *fsq.DeliveryRoot, refusal error) func() error {
	return func() error {
		inspection, err := inspectLeaseLocked(root)
		if err != nil {
			return err
		}
		if inspection.State != LeaseValid {
			return errors.New("preflight ran without a valid session lease")
		}
		return refusal
	}
}

func preflightRoot(t *testing.T, path string) *fsq.DeliveryRoot {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func TestReconcilePreflightRunsUnderLeaseBeforeCreation(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	request.ConfirmTrust = func(Plan, string) (bool, error) { return true, nil }
	refusal := errors.New("reconcile preflight refused")
	request.Preflight = refuseUnderLease(request.Root, refusal)
	if _, err := Reconcile(request); !errors.Is(err, refusal) {
		t.Fatalf("Reconcile preflight error = %v, want %v", err, refusal)
	}
	if backend.creates != 0 {
		t.Fatalf("preflight refusal reached backend Create %d times", backend.creates)
	}
	if _, err := LoadBinding(request.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preflight refusal wrote a binding: %v", err)
	}
	lease, err := AcquireLease(request.Root, "after-preflight-refusal")
	if err != nil {
		t.Fatalf("Reconcile retained the lease after preflight refusal: %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestApplyPreflightRunsBeforeSessionPublication(t *testing.T) {
	request, dependencies, backend, _ := committedRunnableApplyFixture(t)
	refusal := errors.New("apply preflight refused")
	calls := 0
	dependencies.Preflight = func() error {
		calls++
		return refusal
	}
	if _, err := Apply(t.Context(), request, dependencies); !errors.Is(err, refusal) {
		t.Fatalf("Apply preflight error = %v, want %v", err, refusal)
	}
	if calls != 1 || backend.creates != 0 {
		t.Fatalf("preflight calls = %d, backend creates = %d", calls, backend.creates)
	}
	if _, err := os.Stat(request.Prepare.Target.SessionRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preflight refusal published the session: %v", err)
	}
}

func TestApplyPreflightRunsUnderExistingSessionLease(t *testing.T) {
	request, dependencies, backend, _ := committedRunnableApplyFixture(t)
	children := attachApplyChildAcknowledgement(t, backend, true)
	if _, err := Apply(t.Context(), request, dependencies); err != nil {
		t.Fatalf("initial Apply = %v", err)
	}
	// The acknowledgement holds the existing-session lease until it finishes.
	children.Wait()
	backend.mu.Lock()
	backend.inspect = InspectAbsent
	backend.mu.Unlock()
	created := backend.creates
	root := preflightRoot(t, request.Prepare.Target.SessionRoot)
	before, err := LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	refusal := errors.New("existing session preflight refused")
	dependencies.Preflight = refuseUnderLease(root, refusal)
	if _, err := Apply(t.Context(), request, dependencies); !errors.Is(err, refusal) {
		t.Fatalf("existing Apply preflight error = %v, want %v", err, refusal)
	}
	after, err := LoadBinding(root)
	if err != nil || !reflect.DeepEqual(before, after) || backend.creates != created {
		t.Fatalf("existing preflight changed launch state: before=%+v after=%+v creates=%d error=%v", before, after, backend.creates, err)
	}
}

func TestReplaceSeatPreflightRunsUnderLeaseBeforeMutation(t *testing.T) {
	fixture := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	refusal := errors.New("seat preflight refused")
	fixture.req.Preflight = refuseUnderLease(fixture.req.Root, refusal)
	result := ReplaceSeat(fixture.req)
	if result.ExitCode != 6 || result.Reason != "preflight_refused" || result.Remedy == nil || *result.Remedy != refusal.Error() {
		t.Fatalf("seat preflight result = %+v, remedy=%s", result, seatRemedy(result))
	}
	after, err := LoadBinding(fixture.req.Root)
	if err != nil || !reflect.DeepEqual(fixture.binding, after) || len(fixture.respawned) != 0 {
		t.Fatalf("seat preflight mutated launch state: binding=%+v respawned=%v error=%v", after, fixture.respawned, err)
	}
	lease, err := AcquireLease(fixture.req.Root, "after-seat-preflight-refusal")
	if err != nil {
		t.Fatalf("seat replacement retained the lease after preflight refusal: %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}
