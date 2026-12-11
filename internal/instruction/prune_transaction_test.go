package instruction

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func duplicatePruneFixture(t *testing.T) (*fsq.DeliveryRoot, CaptureConfig, TerminalInput, string, string, []byte) {
	t.Helper()
	root, _, cfg, input := captureFixture(t)
	input.Words = strings.Repeat("x", MaxPromptBytes)
	if _, err := CaptureTerminal(root, input); err != nil {
		t.Fatal(err)
	}
	sentDir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	inboxDir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew)
	sent := filepath.Join(sentDir, input.EventID+".md")
	inbox := filepath.Join(inboxDir, input.EventID+".md")
	data, err := root.ReadRegularNoFollow(sent)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.EnsureAgentDir(thread.HumanHandle, fsq.MailboxInboxNew); err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(inboxDir, input.EventID+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.MaxAgeSeconds = 1
	return root, cfg, input, inbox, sent, data
}

func readPruneBytes(t *testing.T, root *fsq.DeliveryRoot, path string) []byte {
	t.Helper()
	data, err := root.ReadRegularNoFollow(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPruneChangedSecondCopyRestoresFirstCopy(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	oldHook := pruneEvidenceStagedHook
	pruneEvidenceStagedHook = func(directory *fsq.DeliveryRoot, stagedName string, index int) error {
		if index == 1 {
			_, err := directory.WriteFileAtomic(".", stagedName, []byte("changed after staging"), 0o600)
			return err
		}
		return nil
	}
	t.Cleanup(func() { pruneEvidenceStagedHook = oldHook })

	paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	if err == nil {
		t.Fatal("changed second copy passed staged revalidation")
	}
	if len(paths) != 0 {
		t.Fatalf("changed set reported removed paths: %v", paths)
	}
	if got := readPruneBytes(t, root, inbox); !bytes.Equal(got, original) {
		t.Fatal("rollback did not restore the first copy byte-for-byte")
	}
	if got := readPruneBytes(t, root, sent); bytes.Equal(got, original) {
		t.Fatal("rollback replaced the changed second copy with stale bytes")
	}
}

func TestPruneFailureAfterStagingRestoresEveryOriginal(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	injected := errors.New("injected post-stage failure")
	oldHook := pruneEvidenceStagedHook
	pruneEvidenceStagedHook = func(directory *fsq.DeliveryRoot, stagedName string, index int) error {
		if index == 1 {
			return injected
		}
		return nil
	}
	t.Cleanup(func() { pruneEvidenceStagedHook = oldHook })

	paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	if !errors.Is(err, injected) {
		t.Fatalf("post-stage error = %v, want injected failure", err)
	}
	if len(paths) != 0 {
		t.Fatalf("failed set reported removed paths: %v", paths)
	}
	for _, path := range []string{inbox, sent} {
		if got := readPruneBytes(t, root, path); !bytes.Equal(got, original) {
			t.Fatalf("%s changed after rollback", path)
		}
		if _, err := root.Stat(filepath.Join(filepath.Dir(path), pruneStageName(filepath.Base(path)))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("rollback left staging for %s: %v", path, err)
		}
	}
}

func TestPruneCrashStagingRestoresOnNextWrite(t *testing.T) {
	root, cfg, input, _, sent, original := duplicatePruneFixture(t)
	stage := filepath.Join(filepath.Dir(sent), pruneStageName(filepath.Base(sent)))
	if err := root.RenameNoReplace(sent, stage); err != nil {
		t.Fatal(err)
	}

	paths, err := pruneEvidence(root, cfg, input.ObservedAt, "", true, nil)
	if err != nil || len(paths) != 0 {
		t.Fatalf("dry run with crash staging = %v, %v", paths, err)
	}
	if _, err := root.Stat(sent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run restored staging: %v", err)
	}
	if _, err := root.Stat(stage); err != nil {
		t.Fatalf("dry run removed crash staging: %v", err)
	}

	paths, err = pruneEvidence(root, cfg, input.ObservedAt, "", false, nil)
	if err != nil || len(paths) != 0 {
		t.Fatalf("recovery run = %v, %v", paths, err)
	}
	if got := readPruneBytes(t, root, sent); !bytes.Equal(got, original) {
		t.Fatal("recovery did not restore original bytes")
	}
	if _, err := root.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restored staging remains: %v", err)
	}
}

func TestPruneCrashStagingConflictKeepsBothCopies(t *testing.T) {
	root, cfg, input, _, sent, original := duplicatePruneFixture(t)
	stage := filepath.Join(filepath.Dir(sent), pruneStageName(filepath.Base(sent)))
	if _, err := root.WriteFileAtomic(filepath.Dir(stage), filepath.Base(stage), []byte("conflicting staged bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	oldWriter := retentionLogger.Writer()
	retentionLogger.SetOutput(&logs)
	t.Cleanup(func() { retentionLogger.SetOutput(oldWriter) })
	paths, err := pruneEvidence(root, cfg, input.ObservedAt, "", false, nil)
	if err != nil || len(paths) != 0 {
		t.Fatalf("conflicting recovery = %v, %v", paths, err)
	}
	if got := readPruneBytes(t, root, sent); !bytes.Equal(got, original) {
		t.Fatal("recovery conflict replaced the original")
	}
	if got := readPruneBytes(t, root, stage); string(got) != "conflicting staged bytes" {
		t.Fatal("recovery conflict removed the staged copy")
	}
	for _, path := range []string{filepath.Join(root.Base(), sent), filepath.Join(root.Base(), stage)} {
		if !strings.Contains(logs.String(), path) {
			t.Fatalf("recovery log %q omits %s", logs.String(), path)
		}
	}
	next := input
	next.EventID = "next-owner-capture"
	next.Words = "new owner words"
	result, err := CaptureTerminal(root, next)
	if err != nil || !result.Captured {
		t.Fatalf("capture after recovery conflict = %#v, %v", result, err)
	}
}

func TestPruneRemovalFailureRestoresRemainingCopies(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	injected := errors.New("injected removal failure")
	oldHook := pruneEvidenceRemoveHook
	pruneEvidenceRemoveHook = func(_ *fsq.DeliveryRoot, _ string, index int) error {
		if index == 0 {
			return injected
		}
		return nil
	}
	t.Cleanup(func() { pruneEvidenceRemoveHook = oldHook })
	paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	if !errors.Is(err, injected) || len(paths) != 0 {
		t.Fatalf("removal failure = %v, %v", paths, err)
	}
	for _, path := range []string{inbox, sent} {
		if got := readPruneBytes(t, root, path); !bytes.Equal(got, original) {
			t.Fatalf("%s was not restored after removal failure", path)
		}
	}
}

func TestPruneFailedRemovalIsNotReportedRemoved(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	injected := errors.New("injected last removal failure")
	oldHook := pruneEvidenceRemoveHook
	pruneEvidenceRemoveHook = func(_ *fsq.DeliveryRoot, _ string, index int) error {
		if index == 1 {
			return injected
		}
		return nil
	}
	t.Cleanup(func() { pruneEvidenceRemoveHook = oldHook })
	paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	if !errors.Is(err, injected) {
		t.Fatalf("last removal error = %v", err)
	}
	if len(paths) != 1 || paths[0] != inbox {
		t.Fatalf("reported removed paths = %v, want only %s", paths, inbox)
	}
	if got := readPruneBytes(t, root, sent); !bytes.Equal(got, original) {
		t.Fatal("failed removal was not restored")
	}
}

func TestPruneRollbackDoesNotReplaceNewOriginal(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	injected := errors.New("injected removal failure")
	newDelivery := []byte("new delivery")
	oldHook := pruneEvidenceRemoveHook
	pruneEvidenceRemoveHook = func(directory *fsq.DeliveryRoot, _ string, index int) error {
		if index == 0 {
			if _, err := directory.WriteFileAtomic(".", filepath.Base(inbox), newDelivery, 0o600); err != nil {
				return err
			}
			return injected
		}
		return nil
	}
	t.Cleanup(func() { pruneEvidenceRemoveHook = oldHook })
	paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	if !errors.Is(err, injected) || len(paths) != 0 {
		t.Fatalf("rollback conflict = %v, %v", paths, err)
	}
	stage := filepath.Join(filepath.Dir(inbox), pruneStageName(filepath.Base(inbox)))
	for _, path := range []string{filepath.Join(root.Base(), inbox), filepath.Join(root.Base(), stage)} {
		if !strings.Contains(err.Error(), path) {
			t.Fatalf("rollback error %q omits %s", err, path)
		}
	}
	if got := readPruneBytes(t, root, inbox); !bytes.Equal(got, newDelivery) {
		t.Fatal("rollback replaced a new original")
	}
	if got := readPruneBytes(t, root, stage); !bytes.Equal(got, original) {
		t.Fatal("rollback conflict lost the staged original")
	}
	if got := readPruneBytes(t, root, sent); !bytes.Equal(got, original) {
		t.Fatal("rollback did not restore the other copy")
	}
}

func TestPruneSuccessDoesNotReportReplacedOriginal(t *testing.T) {
	root, cfg, input, inbox, sent, _ := duplicatePruneFixture(t)
	newDelivery := []byte("new delivery")
	oldHook := pruneEvidenceStagedHook
	pruneEvidenceStagedHook = func(directory *fsq.DeliveryRoot, _ string, index int) error {
		if index == 0 {
			_, err := directory.WriteFileAtomic(".", filepath.Base(inbox), newDelivery, 0o600)
			return err
		}
		return nil
	}
	t.Cleanup(func() { pruneEvidenceStagedHook = oldHook })
	paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != sent {
		t.Fatalf("reported removed paths = %v, want only %s", paths, sent)
	}
	if got := readPruneBytes(t, root, inbox); !bytes.Equal(got, newDelivery) {
		t.Fatal("prune removed the new original")
	}
	if _, err := root.Stat(sent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successfully removed copy still exists: %v", err)
	}
}

func TestPruneCapturesSerializesConcurrentWriters(t *testing.T) {
	root, cfg, input, _, _, _ := duplicatePruneFixture(t)
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	secondDone := make(chan struct{})
	var calls atomic.Int32
	oldHook := pruneEvidenceRemoveHook
	pruneEvidenceRemoveHook = func(_ *fsq.DeliveryRoot, _ string, _ int) error {
		if calls.Add(1) == 1 {
			close(entered)
			<-secondDone
		}
		return nil
	}
	t.Cleanup(func() { pruneEvidenceRemoveHook = oldHook })
	firstResult := make(chan error, 1)
	go func() {
		_, err := pruneCaptures(root, input.ObservedAt.Add(2*time.Second), false, nil)
		firstResult <- err
	}()
	<-entered
	_, secondErr := pruneCaptures(root, input.ObservedAt.Add(2*time.Second), false, nil)
	close(secondDone)
	firstErr := <-firstResult
	if secondErr == nil || !strings.Contains(secondErr.Error(), "owner-evidence lock is busy") {
		t.Fatalf("concurrent prune error = %v, want lock busy", secondErr)
	}
	if firstErr != nil {
		t.Fatalf("first prune after concurrent attempt: %v", firstErr)
	}
}

func TestCaptureRecoversBeforeExistingRecordLookup(t *testing.T) {
	root, _, input, inbox, sent, original := duplicatePruneFixture(t)
	for _, path := range []string{inbox, sent} {
		stage := filepath.Join(filepath.Dir(path), pruneStageName(filepath.Base(path)))
		if err := root.RenameNoReplace(path, stage); err != nil {
			t.Fatal(err)
		}
	}
	next := input
	next.Words = "different words for the same source event"
	result, err := CaptureTerminal(root, next)
	if err == nil || !strings.Contains(err.Error(), "different existing owner record") {
		t.Fatalf("same-ID capture after crash = %#v, %v", result, err)
	}
	if got := readPruneBytes(t, root, sent); !bytes.Equal(got, original) {
		t.Fatal("same-ID capture overwrote recovered evidence")
	}
}

func TestPruneRecoveryIgnoresUnsafeStagedEntries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires additional Windows privileges")
	}
	root, _, _, _, sent, _ := duplicatePruneFixture(t)
	directory := filepath.Dir(sent)
	linkOriginal := "unsafe-link.md"
	linkStage := filepath.Join(directory, pruneStageName(linkOriginal))
	if err := os.Symlink("/etc/hosts", filepath.Join(root.Base(), linkStage)); err != nil {
		t.Fatal(err)
	}
	controlOriginal := "unsafe\nname.md"
	controlStage := filepath.Join(directory, pruneStageName(controlOriginal))
	if _, err := root.WriteFileAtomic(directory, filepath.Base(controlStage), []byte("staged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recoverStagedPruneEvidence(root, false); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{linkStage, controlStage} {
		if _, err := root.Lstat(stage); err != nil {
			t.Fatalf("unsafe staged entry was removed: %v", err)
		}
	}
	for _, original := range []string{filepath.Join(directory, linkOriginal), filepath.Join(directory, controlOriginal)} {
		if _, err := root.Lstat(original); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unsafe staged entry restored %q: %v", original, err)
		}
	}
}
