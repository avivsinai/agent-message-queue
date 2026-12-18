package instruction

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func reopenImportRoot(t *testing.T, path string) *fsq.DeliveryRoot {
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

func TestImportORResumesPartialBatch(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testImportBundle(t)
	plan, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, ImportPlan{records: plan.records[:1]}); err != nil {
		t.Fatal(err)
	}
	resumed, err := PlanImport(fixture.root, bundle)
	if err != nil || resumed.Created != 1 || resumed.Skipped != 1 {
		t.Fatalf("resumed plan = %#v, %v", resumed, err)
	}
	if err := CommitImport(fixture.root, resumed); err != nil {
		t.Fatal(err)
	}
	final, err := PlanImport(fixture.root, bundle)
	if err != nil || final.Created != 0 || final.Skipped != 2 {
		t.Fatalf("final plan = %#v, %v", final, err)
	}
}

func TestImportORConcurrentIdenticalCommitWritesOneCopy(t *testing.T) {
	fixture := newImportFixture(t)
	other := reopenImportRoot(t, fixture.root.Base())
	bundle := testImportBundle(t)
	first, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	second, err := PlanImport(other, bundle)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	errs := make(chan error, 2)
	var writers sync.WaitGroup
	for _, commit := range []struct {
		root *fsq.DeliveryRoot
		plan ImportPlan
	}{{fixture.root, first}, {other, second}} {
		writers.Add(1)
		go func() {
			defer writers.Done()
			<-start
			errs <- CommitImport(commit.root, commit.plan)
		}()
	}
	close(start)
	writers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent identical import: %v", err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(fixture.root.Base(), "agents", thread.HumanHandle, "outbox", "sent"))
	if err != nil || len(entries) != len(bundle.Records) {
		t.Fatalf("imported sent entries = %d, %v", len(entries), err)
	}
}

func TestImportORCommitConflictWritesNothing(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testImportBundle(t)
	plan, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	other := testImportBundle(t)
	other.Records = []ImportRecord{other.Records[1]}
	other.Records[0].CreatedAt = "2026-01-01T02:00:01Z"
	otherPlan, err := PlanImport(fixture.root, other)
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, otherPlan); err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, plan); !errors.Is(err, ErrImportConflict) {
		t.Fatalf("commit error = %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(fixture.root.Base(), "agents", thread.HumanHandle, "outbox", "sent"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("conflicting batch left %d files, %v", len(entries), err)
	}
}

func TestImportORConcurrentTimestampChangeConflicts(t *testing.T) {
	fixture := newImportFixture(t)
	other := reopenImportRoot(t, fixture.root.Base())
	bundle := testImportBundle(t)
	bundle.Records = bundle.Records[:1]
	changed := bundle
	changed.Records = append([]ImportRecord(nil), bundle.Records...)
	changed.Records[0].CreatedAt = "2026-01-01T00:00:01Z"
	first, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	second, err := PlanImport(other, changed)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	errs := make(chan error, 2)
	var writers sync.WaitGroup
	for _, commit := range []struct {
		root *fsq.DeliveryRoot
		plan ImportPlan
	}{{fixture.root, first}, {other, second}} {
		writers.Add(1)
		go func() {
			defer writers.Done()
			<-start
			errs <- CommitImport(commit.root, commit.plan)
		}()
	}
	close(start)
	writers.Wait()
	close(errs)
	succeeded, conflicted := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrImportConflict):
			conflicted++
		default:
			t.Fatalf("unexpected concurrent import error: %v", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("timestamp race: succeeded=%d conflicted=%d", succeeded, conflicted)
	}
	entries, err := os.ReadDir(filepath.Join(fixture.root.Base(), "agents", thread.HumanHandle, "outbox", "sent"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("timestamp race sent entries = %d, %v", len(entries), err)
	}
}

func TestImportORRejectsNativeLifecycleProof(t *testing.T) {
	fixture := newImportFixture(t)
	bundle := testImportBundle(t)
	bundle.Records = bundle.Records[:1]
	plan, err := PlanImport(fixture.root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(fixture.root, plan); err != nil {
		t.Fatal(err)
	}
	id := CanonicalImportID(bundle.Source.System, bundle.Records[0], importRoleRecord, bundle.Records[0].CreatedAt)
	for _, operation := range []string{ActionPromote, ActionResolve, ActionSupersede} {
		action := newTestAction(operation, "owner-terminal", id)
		switch operation {
		case ActionPromote:
			action.Kind = TypeInstruction
			action.Assignee = "synthetic-worker"
		case ActionResolve:
			action.ExpectedID = id
			action.State = StateDone
		case ActionSupersede:
			action.ExpectedID = id
			action.InstructionSHA256 = Digest(bundle.Records[0].Words)
			action.SuccessorID = "another-record"
		}
		if _, _, err := Apply(fixture.root, action); !errors.Is(err, ErrUnsupportedProof) {
			t.Fatalf("%s imported proof error = %v", operation, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(fixture.root.Base(), "agents", thread.HumanHandle, "outbox", "sent"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("proof attempts wrote records = %d, %v", len(entries), err)
	}
}
