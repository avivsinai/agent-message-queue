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
