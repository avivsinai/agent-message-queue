package launch

import (
	"errors"
	"os"
	"reflect"
	"testing"
)

// Zap Z7: a moved root must recreate its declared layout, not replay or close
// resources that belong to its former host.
func foreignRestoreFixture(t *testing.T, backend *reconcileBackend) ReconcileRequest {
	req := reconcileFixture(t, backend)
	req.Rebind = true
	req.ConfirmRebind = func(binding BindingRecord, foreign bool) (RebindDisposition, bool, error) {
		if !foreign || binding.HostIdentity != "host:old" {
			t.Fatalf("rebind binding = %#v, foreign = %t", binding, foreign)
		}
		return RebindLeave, true, nil
	}
	req.Placement = &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutMain, StaggerMS: 250, ConsultantNs: []int{1, 2}}
	backend.createCheck = func(create CreateRequest) error {
		if !reflect.DeepEqual(create.Placement, req.Placement) {
			t.Fatalf("Create placement = %#v, want declared %#v", create.Placement, req.Placement)
		}
		return nil
	}
	writeReconcileBinding(t, req, backend, backend.Detect().Profile.Identity())
	writeDryRunWholeLayoutJournal(t, req, backend)
	for _, mutate := range []func(*BindingRecord, *LaunchJournal){
		func(binding *BindingRecord, _ *LaunchJournal) {
			binding.HostIdentity = "host:old"
			binding.LaunchNonce = testLaunchNonce
			binding.Resources.Resources[0].OpaqueID = "resource:old"
		},
		func(_ *BindingRecord, journal *LaunchJournal) { journal.HostIdentity = "host:old" },
	} {
		binding, err := LoadBinding(req.Root)
		if err != nil {
			t.Fatal(err)
		}
		journal, err := LoadJournal(req.Root)
		if err != nil {
			t.Fatal(err)
		}
		mutate(&binding, &journal)
		lease, err := AcquireLease(req.Root, testLaunchNonce)
		if err != nil {
			t.Fatal(err)
		}
		if err := WriteBinding(req.Root, lease, binding); err != nil {
			t.Fatal(err)
		}
		if err := WriteJournal(req.Root, lease, journal); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
	}

	before, err := LoadJournal(req.Root)
	if err != nil || before.HostIdentity != "host:old" {
		t.Fatalf("fixture foreign journal = %#v, %v", before, err)
	}
	return req
}

func TestReconcileForeignBindingCreatesDeclaredLayoutWithFreshIdentity(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	req := foreignRestoreFixture(t, backend)
	result, err := Reconcile(req)
	if err != nil || result.Outcome != OutcomeCreated || result.AggregateCode != 0 {
		t.Fatalf("foreign restore = %#v, %v", result, err)
	}
	if backend.creates != 1 || backend.closes != 0 || backend.reclaims != 0 || backend.focuses != 0 {
		t.Fatalf("foreign restore backend calls: creates=%d closes=%d reclaims=%d focuses=%d", backend.creates, backend.closes, backend.reclaims, backend.focuses)
	}
	created, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if created.Resources.Resources[0].OpaqueID == "resource:old" {
		t.Fatal("destination reused the foreign resource identity")
	}
	if created.HostIdentity != "host:test" || created.InstanceIdentity != "instance:test" || created.LaunchNonce == "" {
		t.Fatalf("fresh destination binding = %#v", created)
	}
	if !reflect.DeepEqual(created.Placement.Effective, *req.Placement) {
		t.Fatalf("published placement = %#v, want %#v", created.Placement.Effective, *req.Placement)
	}
	if _, err := LoadJournal(req.Root); !os.IsNotExist(err) {
		t.Fatalf("foreign journal remains after durable destination create: %v", err)
	}
}

func TestReconcileForeignRestoreCreateFailurePreservesJournal(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent, createErr: errors.New("create failed")}
	req := foreignRestoreFixture(t, backend)
	result, err := Reconcile(req)
	if err != nil || result.Outcome == OutcomeCreated {
		t.Fatalf("failed foreign Create = %#v, %v", result, err)
	}
	journal, loadErr := LoadJournal(req.Root)
	if loadErr != nil || journal.HostIdentity != "host:old" {
		t.Fatalf("foreign journal after failed Create = %#v, %v", journal, loadErr)
	}
	binding, loadErr := LoadBinding(req.Root)
	if loadErr != nil || binding.HostIdentity != "host:old" || binding.Resources.Resources[0].OpaqueID != "resource:old" {
		t.Fatalf("old binding after failed Create = %#v, %v", binding, loadErr)
	}
}
