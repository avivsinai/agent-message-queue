package instruction

import (
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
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

// Rerunning the same bundle after an interrupted import must be idempotent.
func TestImportCompletionAfterCrashMatchesCleanRun(t *testing.T) {
	clean := newImportFixture(t)
	crashed := newImportFixture(t)
	bundle := testImportBundle(t)
	plan, err := PlanImportAt(clean.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	assignments, err := ImportAssignments(plan)
	if err != nil {
		t.Fatal(err)
	}
	digest := Digest(encodeImportBundle(t, bundle))
	reservedAt := time.Now().UTC()
	if err := displayid.Reserve(clean.root, digest, assignments, nil, reservedAt); err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(clean.root, plan); err != nil {
		t.Fatal(err)
	}
	if err := displayid.ImportBatch(clean.root, digest, assignments, nil); err != nil {
		t.Fatal(err)
	}

	if err := displayid.Reserve(crashed.root, digest, assignments, nil, reservedAt); err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(crashed.root, plan); err != nil {
		t.Fatal(err)
	}
	resumed, err := PlanImportAt(crashed.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	resumedAssignments, err := ImportAssignments(resumed)
	if err != nil {
		t.Fatal(err)
	}
	if err := displayid.Reserve(crashed.root, digest, resumedAssignments, nil, reservedAt); err != nil {
		t.Fatal(err)
	}
	if err := CommitImport(crashed.root, resumed); err != nil {
		t.Fatal(err)
	}
	if err := displayid.ImportBatch(crashed.root, digest, resumedAssignments, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := importCommittedFiles(t, crashed.root), importCommittedFiles(t, clean.root); !reflect.DeepEqual(got, want) {
		t.Fatalf("crash rerun files differ:\nclean %#v\nrerun %#v", want, got)
	}
}

func importCommittedFiles(t *testing.T, root *fsq.DeliveryRoot) map[string]string {
	t.Helper()
	files := map[string]string{}
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	entries, err := root.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := root.ReadRegularNoFollow(dir + "/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = string(data)
	}
	sidecar, err := root.ReadRegularNoFollow(displayid.SidecarPath)
	if err != nil {
		t.Fatal(err)
	}
	files[displayid.SidecarPath] = string(sidecar)
	return files
}

// The import contract requires identical concurrent commits to leave one copy.
func TestImportORConcurrentIdenticalCommitWritesOneCopy(t *testing.T) {
	fixture := newImportFixture(t)
	other := reopenImportRoot(t, fixture.root.Base())
	bundle := testImportBundle(t)
	first, err := PlanImportAt(fixture.root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	second, err := PlanImportAt(other, bundle, time.Now().UTC())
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
