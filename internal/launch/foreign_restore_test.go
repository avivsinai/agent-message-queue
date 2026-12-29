package launch

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapmoved"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// Zap Z7: a moved root plans from its local declaration. The old host's
// journal and terminal identities are history, never a plan or a recovery source.
func foreignJournalFixture(t *testing.T) (ReconcileRequest, *reconcileBackend) {
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	req := reconcileFixture(t, backend)
	req.Placement = &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutMain, StaggerMS: 250, ConsultantNs: []int{1, 2}}
	writeReconcileBinding(t, req, backend, backend.Detect().Profile.Identity())
	writeDryRunWholeLayoutJournal(t, req, backend)
	for _, mutate := range []func(*BindingRecord, *LaunchJournal){
		func(binding *BindingRecord, _ *LaunchJournal) {
			binding.HostIdentity = "host:old"
			binding.Resources.Resources[0].OpaqueID = "resource:old"
		},
		func(_ *BindingRecord, journal *LaunchJournal) {
			journal.HostIdentity = "host:old"
			journal.Placement.Requested = &Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutMain, StaggerMS: 900, ConsultantNs: []int{9}}
			journal.Placement.Effective = *journal.Placement.Requested
		},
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
	return req, backend
}

func activateDestination(t *testing.T, root *fsq.DeliveryRoot) {
	t.Helper()
	control := filepath.Join(t.TempDir(), "control")
	if err := zapgate.SlotAdd(root.Base(), control, "demo", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	tx := strings.Repeat("1", 32)
	h := zaptx.Hello{Proto: 1, Tx: tx, Env: "demo", SrcSlot: "fedcba9876543210fedcba9876543210", DstSlot: "0123456789abcdef0123456789abcdef", Role: zaptx.Source, Epoch: 1, Predecessor: strings.Repeat("0", 64), Nonce: strings.Repeat("2", 32)}
	if err := zaptx.Start(root.Base(), "peer", h, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		return zaptx.Slot{Env: h.Env, Local: h.DstSlot, Remote: h.SrcSlot, Peer: "peer", Role: zaptx.Destination}, zaptx.History{GrantHash: h.Predecessor}, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []zaptx.Record{
		{Phase: "prepared", Plan: strings.Repeat("3", 64), Digest: strings.Repeat("4", 64), Nonce: strings.Repeat("5", 32)},
		{Phase: "granted", GrantHash: zaptx.GrantDigest(tx, zaptx.Begin{Env: h.Env, SrcSlot: h.SrcSlot, DstSlot: h.DstSlot, Role: zaptx.Destination, Peer: "peer", Epoch: h.Epoch, Predecessor: h.Predecessor, Nonce: h.Nonce}, zaptx.Prepared{Tx: tx, Digest: strings.Repeat("4", 64), Nonce: strings.Repeat("5", 32)})},
		{Phase: "active", Epoch: 1, At: time.Now().UTC()},
	} {
		if err := zaptx.Append(root.Base(), tx, step); err != nil {
			t.Fatal(err)
		}
	}
	if err := zaptx.RecoverDestination(root.Base(), tx); err != nil {
		t.Fatal(err)
	}
	owned, err := zapmoved.DestinationOwns(root.Base())
	if err != nil || !owned {
		t.Fatalf("destination ownership proof: %v, %v", owned, err)
	}
}

func TestReconcileForeignJournalPlansFreshDeclaredLayout(t *testing.T) {
	req, backend := foreignJournalFixture(t)
	activateDestination(t, req.Root)
	admission, err := zapgate.Admit(req.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Release()
	backend.createCheck = func(create CreateRequest) error {
		if !reflect.DeepEqual(create.Placement, req.Placement) {
			t.Fatalf("Create placement = %#v, want local declaration %#v", create.Placement, req.Placement)
		}
		return nil
	}
	result, err := Reconcile(req)
	if err != nil || result.Outcome != OutcomeCreated || result.AggregateCode != 0 {
		t.Fatalf("foreign restore = %#v, %v", result, err)
	}
	if backend.creates != 1 || backend.closes != 0 || backend.reclaims != 0 || backend.focuses != 0 {
		t.Fatalf("backend calls: creates=%d closes=%d reclaims=%d focuses=%d", backend.creates, backend.closes, backend.reclaims, backend.focuses)
	}
	created, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if created.HostIdentity != "host:test" || created.LaunchNonce == testLaunchNonce {
		t.Fatalf("destination did not mint a fresh local generation: %#v", created)
	}
	if created.Resources.Resources[0].OpaqueID == "resource:old" || created.Placement.Effective.LauncherPane != "" {
		t.Fatalf("destination reused foreign terminal identity: %#v", created)
	}
	if !reflect.DeepEqual(created.Placement.Effective, *req.Placement) {
		t.Fatalf("effective placement = %#v, want %#v", created.Placement.Effective, *req.Placement)
	}
	if _, err := LoadJournal(req.Root); err == nil {
		t.Fatal("successful local Create did not retire its journal")
	}
}

func TestReconcileForeignJournalCrashUsesLocalWriteAhead(t *testing.T) {
	req, backend := foreignJournalFixture(t)
	activateDestination(t, req.Root)
	admission, admissionErr := zapgate.Admit(req.Root.Base())
	if admissionErr != nil {
		t.Fatal(admissionErr)
	}
	defer admission.Release()
	req.CrashHook = func(point string) error {
		if point == "journal_written" {
			return errors.New("crash after local journal write")
		}
		return nil
	}
	_, err := Reconcile(req)
	if err == nil || backend.creates != 0 {
		t.Fatalf("journal_written crash: creates=%d err=%v", backend.creates, err)
	}
	journal, loadErr := LoadJournal(req.Root)
	if loadErr != nil || journal.HostIdentity != "host:test" || journal.LaunchNonce == testLaunchNonce {
		t.Fatalf("write-ahead journal = %#v, %v", journal, loadErr)
	}
	req.CrashHook = nil
	result, err := Reconcile(req)
	if err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("local journal recovery = %#v, %v", result, err)
	}
	if result.Plan == nil || len(result.Plan.Agents) != 1 || result.Plan.Agents[0].LaunchNonce != journal.LaunchNonce {
		t.Fatalf("recovery did not use local generation: %#v", result.Plan)
	}
}

func TestReconcileLocalJournalWithoutMoveProofKeepsForeignBindingConflict(t *testing.T) {
	req, backend := foreignJournalFixture(t)
	activateDestination(t, req.Root)
	admission, err := zapgate.Admit(req.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	req.CrashHook = func(point string) error {
		if point == "journal_written" {
			return errors.New("crash after local journal write")
		}
		return nil
	}
	if _, err := Reconcile(req); err == nil {
		t.Fatal("expected write-ahead crash")
	}
	admission.Release()
	if err := os.Remove(filepath.Join(req.Root.Base(), "meta", "zap-binding")); err != nil {
		t.Fatal(err)
	}
	req.CrashHook = nil
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reason != "launch_journal_binding_conflict" || backend.creates != 0 || backend.reclaims != 0 {
		t.Fatalf("unproven local recovery: %+v creates=%d reclaims=%d", result, backend.creates, backend.reclaims)
	}
}

func TestReconcileForeignJournalFailedCreatePreservesEvidence(t *testing.T) {
	req, backend := foreignJournalFixture(t)
	activateDestination(t, req.Root)
	admission, err := zapgate.Admit(req.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Release()
	before, err := LoadJournal(req.Root)
	if err != nil || before.HostIdentity != "host:old" {
		t.Fatalf("foreign journal before Create = %#v, %v", before, err)
	}
	backend.createErr = errors.New("create failed")
	backend.definiteErr = true
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reason == "" || backend.creates != 1 || backend.closes != 0 {
		t.Fatalf("failed Create: %+v creates=%d closes=%d", result, backend.creates, backend.closes)
	}
	after, err := LoadJournal(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if after.HostIdentity != "host:test" || after.LaunchNonce == testLaunchNonce {
		t.Fatalf("failed Create lost local recovery evidence: %#v", after)
	}
	backend.createErr, backend.definiteErr = nil, false
	result, err = Reconcile(req)
	if err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("local recovery after failed Create = %#v, %v", result, err)
	}
}

func TestReconcileForeignJournalWithoutDestinationProofRefuses(t *testing.T) {
	req, backend := foreignJournalFixture(t)
	writeReconcileConversation(t, req, ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CaptureReady,
		Identity: ConversationIdentity{Provider: "codex", ID: testConversationID}, LaunchNonce: testLaunchNonce,
		ExecutionEvidence: reconcileExecutionEvidence(backend, testLaunchNonce),
	})
	result, err := Reconcile(req)
	if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "foreign_binding" {
		t.Fatalf("foreign journal without destination proof = %#v, %v", result, err)
	}
	// agent-message-queue-cxgm.4: a rebind stops at the journal too, so the
	// remedy names the command that removes it.
	if command := "amq cleanup --launch-journal --root " + shellQuote(req.Root.Base()); !strings.Contains(result.Remedy, `belongs to another host (recorded as "host:old")`) ||
		!strings.HasSuffix(result.Remedy, command) {
		t.Fatalf("foreign journal remedy = %q, want %q", result.Remedy, command)
	}
	if backend.creates != 0 || backend.closes != 0 {
		t.Fatalf("old backend was touched: creates=%d closes=%d", backend.creates, backend.closes)
	}
}

// Review found that a moved journal let a failed local adoption skip rebind.
func TestMovedHistoryCannotBypassLocalInstanceDrift(t *testing.T) {
	req, backend := foreignJournalFixture(t)
	b, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	b.HostIdentity = req.HostIdentity
	b.InstanceIdentity = "instance:previous"
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteBinding(req.Root, lease, b); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	activateDestination(t, req.Root)
	admission, err := zapgate.Admit(req.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Release()
	result, err := Reconcile(req)
	if err != nil || backend.creates != 0 || result.Outcome != OutcomeActionRequired || result.Reason != "foreign_binding" {
		t.Fatalf("host=%q outcome=%v reason=%s creates=%d err=%v", b.HostIdentity, result.Outcome, result.Reason, backend.creates, err)
	}
}
