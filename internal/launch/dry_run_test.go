package launch

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReconcileDryRunPreservesStateWithOrWithoutTrust(t *testing.T) {
	backend := &reconcileBackend{name: "dry-run-test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	trustRoot := t.TempDir()
	var err error
	request.TrustStore, err = OpenTrustStore(trustRoot, request.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	rootBefore := snapshotDryRunTree(t, request.Root.Base())
	trustBefore := snapshotDryRunTree(t, trustRoot)
	request.ConfirmTrust = func(Plan, string) (bool, error) {
		t.Fatal("dry-run requested persisted trust confirmation")
		return false, nil
	}
	request.DryRun = true

	untrusted, err := Reconcile(request)
	if err != nil || untrusted.AggregateCode != 6 || untrusted.Reason != "untrusted_config_digest" ||
		untrusted.Plan == nil || len(untrusted.Plan.Agents) != 1 {
		t.Fatalf("untrusted dry-run = %#v, %v", untrusted, err)
	}
	if got := snapshotDryRunTree(t, request.Root.Base()); !reflect.DeepEqual(got, rootBefore) {
		t.Fatalf("untrusted dry-run changed session state: before=%v after=%v", rootBefore, got)
	}
	if got := snapshotDryRunTree(t, trustRoot); !reflect.DeepEqual(got, trustBefore) {
		t.Fatalf("untrusted dry-run changed trust state: before=%v after=%v", trustBefore, got)
	}
	if err := request.TrustStore.Replace(TrustRecord{SemanticDigest: untrusted.SemanticDigest}); err != nil {
		t.Fatal(err)
	}
	trustBefore = snapshotDryRunTree(t, trustRoot)

	trusted, err := Reconcile(request)
	if err != nil || trusted.AggregateCode != 0 || trusted.Outcome != OutcomeWouldCreate || trusted.Plan == nil {
		t.Fatalf("trusted dry-run = %#v, %v", trusted, err)
	}
	if trusted.SemanticDigest != untrusted.SemanticDigest {
		t.Fatal("dry-run changed the project trust digest without a declaration change")
	}
	if backend.creates != 0 {
		t.Fatalf("dry-run created %d backends", backend.creates)
	}
	if got := snapshotDryRunTree(t, request.Root.Base()); !reflect.DeepEqual(got, rootBefore) {
		t.Fatalf("dry-run changed session state: before=%v after=%v", rootBefore, got)
	}
	if got := snapshotDryRunTree(t, trustRoot); !reflect.DeepEqual(got, trustBefore) {
		t.Fatalf("dry-run changed trust state: before=%v after=%v", trustBefore, got)
	}
}

func TestReconcileDryRunPreservesPublishedSeatJournal(t *testing.T) {
	fixture := newRexRecoveryFixture(t, true, "first", "second")
	fixture.exit(t, "first")
	var saved LaunchJournal
	fixture.wrapper = func(handle, block string) {
		var err error
		if saved, err = LoadJournal(fixture.request.Root); err != nil {
			t.Fatal(err)
		}
		fixture.acknowledge(t, handle, block)
	}
	first, err := Reconcile(fixture.request)
	if err != nil || first.Outcome != OutcomeRecovered {
		t.Fatalf("prepare published intent: %#v, %v", first, err)
	}
	lease, err := AcquireLease(fixture.request.Root, saved.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteJournal(fixture.request.Root, lease, saved); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	journalPath := JournalPath(fixture.request.Root.Base())
	journalBefore, err := os.ReadFile(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	bindingBefore := fixture.binding(t)
	rootBefore := snapshotDryRunTree(t, fixture.request.Root.Base())
	callsBefore := append([]string(nil), fixture.fake.calls...)
	fixture.request.DryRun = true

	result, err := Reconcile(fixture.request)
	if err != nil || result.AggregateCode != 6 || result.Outcome != OutcomeActionRequired ||
		result.Reason != "rex_seat_recovery_unfinished" {
		t.Fatalf("dry-run with a published intent = %#v, %v", result, err)
	}
	if after, err := os.ReadFile(journalPath); err != nil || string(after) != string(journalBefore) {
		t.Fatalf("dry-run changed the published journal: %v", err)
	}
	if after := fixture.binding(t); !reflect.DeepEqual(after, bindingBefore) {
		t.Fatalf("dry-run changed the published binding: before=%#v after=%#v", bindingBefore, after)
	}
	if got := snapshotDryRunTree(t, fixture.request.Root.Base()); !reflect.DeepEqual(got, rootBefore) {
		t.Fatalf("dry-run changed session state: before=%v after=%v", rootBefore, got)
	}
	if !reflect.DeepEqual(fixture.fake.calls, callsBefore) {
		t.Fatalf("dry-run issued Rex calls: before=%v after=%v", callsBefore, fixture.fake.calls)
	}
}

func snapshotDryRunTree(t *testing.T, root string) map[string]string {
	t.Helper()
	contents := make(map[string]string)
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			contents[path] = fmt.Sprintf("directory %o", info.Mode().Perm())
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		contents[path] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return contents
}
