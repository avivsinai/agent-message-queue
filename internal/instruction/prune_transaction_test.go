package instruction

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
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

func writePruneReference(t *testing.T, root *fsq.DeliveryRoot, id, reference string) {
	t.Helper()
	msg := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id,
		From: "lead", To: []string{thread.HumanHandle}, Thread: CaptureThread,
		Kind: format.KindDecision, Created: "2026-01-02T03:04:05Z", Refs: []string{reference}}, Body: "reference"}
	data, err := msg.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew)
	if _, err := root.WriteFileAtomic(dir, id+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPruneReaderReportsVanishedOwnerHistoryEntry(t *testing.T) {
	root, _, _, _ := captureFixture(t)
	writePruneReference(t, root, "reference-a", "evidence-x")
	writePruneReference(t, root, "vanishing-entry", "")
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew)
	var readErr error
	err := withCapturePath(root, false, func(directory *fsq.DeliveryRoot) error {
		entries, err := directory.ReadDir(".")
		if err != nil {
			return err
		}
		if err := directory.Remove("vanishing-entry.md"); err != nil {
			return err
		}
		_, readErr = readPruneEvidenceDir(directory, dir, entries, time.Time{})
		return nil
	}, "agents", thread.HumanHandle, "inbox", "new")
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "vanishing-entry.md")
	if readErr == nil || !strings.Contains(readErr.Error(), missing) {
		t.Fatalf("vanished entry error = %v, want path %s", readErr, missing)
	}
}

func TestPruneUnreadableOwnerHistoryStopsBeforeDelete(t *testing.T) {
	root, cfg, input, inbox, sent, _ := duplicatePruneFixture(t)
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxNew)
	if _, err := root.WriteFileAtomic(dir, "unreadable-reference.md", []byte("---json\n{"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	if err == nil {
		t.Error("retention proceeded with an incomplete reference set")
	}
	if len(paths) != 0 {
		t.Errorf("uncertain retention reported deleted paths: %v", paths)
	}
	for _, path := range []string{inbox, sent} {
		if _, err := root.Stat(path); err != nil {
			t.Errorf("uncertain references allowed deletion of %s: %v", path, err)
		}
	}
}

func TestPruneRejectsCopyThatDiffersFromVerifiedOwnerEvidence(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	message, err := format.ReadMessageFileRoot(root, sent)
	if err != nil {
		t.Fatal(err)
	}
	message.Header.From = "alice"
	foreign, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Dir(inbox), filepath.Base(inbox), foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	if err == nil {
		t.Error("retention accepted a copy that disagrees with verified owner evidence")
	}
	if len(paths) != 0 {
		t.Errorf("mismatched group reported deleted paths: %v", paths)
	}
	if got := readPruneBytes(t, root, sent); !bytes.Equal(got, original) {
		t.Error("verified owner evidence was deleted or changed")
	}
	if got := readPruneBytes(t, root, inbox); !bytes.Equal(got, foreign) {
		t.Error("mismatched inbox copy was deleted or changed")
	}
}

func swapPruneHeaderLines(original []byte) []byte {
	lines := bytes.Split(original, []byte("\n"))
	for i := 2; i+1 < len(lines); i++ {
		a, b := lines[i], lines[i+1]
		if bytes.HasPrefix(a, []byte("  \"")) && bytes.HasPrefix(b, []byte("  \"")) &&
			bytes.HasSuffix(a, []byte(",")) && bytes.HasSuffix(b, []byte(",")) && !bytes.Equal(a, b) {
			out := make([][]byte, len(lines))
			copy(out, lines)
			out[i], out[i+1] = b, a
			return bytes.Join(out, []byte("\n"))
		}
	}
	return nil
}

func TestPruneRejectsByteDifferentCopyWithSameMessage(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	altered := bytes.Replace(original, []byte("{"), []byte("{\n  \"x-extra\": true,"), 1)
	if bytes.Equal(altered, original) {
		t.Fatal("fixture did not change the encoded bytes")
	}
	if _, err := root.WriteFileAtomic(filepath.Dir(inbox), filepath.Base(inbox), altered, 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	if err == nil {
		t.Error("retention accepted a byte-different copy of verified evidence")
	}
	if len(paths) != 0 {
		t.Errorf("byte-different group reported deleted paths: %v", paths)
	}
	if got := readPruneBytes(t, root, sent); !bytes.Equal(got, original) {
		t.Error("verified owner bytes were deleted or changed")
	}
	if got := readPruneBytes(t, root, inbox); !bytes.Equal(got, altered) {
		t.Error("byte-different inbox copy was deleted or changed")
	}

	root, cfg, input, inbox, sent, original = duplicatePruneFixture(t)
	altered = swapPruneHeaderLines(original)
	if len(altered) != len(original) || bytes.Equal(altered, original) {
		t.Fatal("fixture is not a same-length byte change")
	}
	beforeMessage, err := format.ParseMessage(original)
	if err != nil {
		t.Fatal(err)
	}
	afterMessage, err := format.ParseMessage(altered)
	if err != nil || !reflect.DeepEqual(afterMessage, beforeMessage) {
		t.Fatalf("line swap changed the parsed message: %v", err)
	}
	if _, err := root.WriteFileAtomic(filepath.Dir(inbox), filepath.Base(inbox), altered, 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err = pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	if err == nil || len(paths) != 0 {
		t.Fatalf("same-length byte-different group = %v, %v", paths, err)
	}
	for _, path := range []string{inbox, sent} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("same-length group lost %s: %v", path, err)
		}
	}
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
	generationPath := filepath.Join("agents", thread.HumanHandle, ".instruction-capture-generation")
	beforeGeneration, beforeGenerationErr := root.ReadRegularNoFollow(generationPath)
	if beforeGenerationErr != nil && !errors.Is(beforeGenerationErr, os.ErrNotExist) {
		t.Fatal(beforeGenerationErr)
	}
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
	afterGeneration, afterGenerationErr := root.ReadRegularNoFollow(generationPath)
	if beforeGenerationErr == nil {
		if afterGenerationErr != nil || !bytes.Equal(afterGeneration, beforeGeneration) {
			t.Fatalf("complete rollback changed coordination state: %q, %v", afterGeneration, afterGenerationErr)
		}
	} else if !errors.Is(afterGenerationErr, os.ErrNotExist) {
		t.Fatalf("complete rollback left new coordination state: %v", afterGenerationErr)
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
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(filepath.Dir(sent), pruneStageName(filepath.Base(sent)))
	conflictInput := input
	conflictInput.Words = "conflicting staged bytes"
	conflictInput.SourceBodySHA256 = Digest(conflictInput.Words)
	_, conflictData, reason, err := prepareCaptureMessage(root, cfg, conflictInput)
	if err != nil || reason != "" {
		t.Fatalf("prepare conflict = %q, %v", reason, err)
	}
	if _, err := root.WriteFileAtomic(filepath.Dir(stage), filepath.Base(stage), conflictData, 0o600); err != nil {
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
	entries, err := root.ReadDir(filepath.Dir(sent))
	if err != nil {
		t.Fatal(err)
	}
	var conflict string
	for _, entry := range entries {
		if pruneConflictName(entry.Name()) {
			if conflict != "" {
				t.Fatal("recovery created more than one conflict copy")
			}
			conflict = filepath.Join(filepath.Dir(sent), entry.Name())
		}
	}
	if conflict == "" {
		t.Fatal("recovery did not park the conflict under a unique name")
	}
	if got := readPruneBytes(t, root, conflict); !bytes.Equal(got, conflictData) {
		t.Fatal("recovery conflict removed the staged copy")
	}
	for _, path := range []string{filepath.Join(root.Base(), sent), filepath.Join(root.Base(), conflict)} {
		if !strings.Contains(logs.String(), path) {
			t.Fatalf("recovery log %q omits %s", logs.String(), path)
		}
	}
	if err := recoverStagedPruneEvidence(root, false); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(logs.String(), "\n"); got != 1 {
		t.Fatalf("kept conflict produced %d log lines, want one", got)
	}
	if count, err := CountPruneConflicts(root); err != nil || count != 1 {
		t.Fatalf("conflict count = %d, %v", count, err)
	}
	next := input
	next.EventID = "next-owner-capture"
	next.Words = "new owner words"
	next.ObservedAt = input.ObservedAt.Add(2 * time.Second)
	result, err := CaptureTerminal(root, next)
	if err != nil || !result.Captured {
		t.Fatalf("capture after recovery conflict = %#v, %v", result, err)
	}
	// A conflict that differs from the verified original keeps the whole group.
	for _, path := range []string{sent, conflict} {
		if _, err := root.Stat(path); err != nil {
			t.Fatalf("conflicting group was not preserved: %v", err)
		}
	}
	if count, err := CountPruneConflicts(root); err != nil || count != 1 {
		t.Fatalf("conflict count after refused pruning = %d, %v", count, err)
	}
	if strings.Contains(logs.String(), "retention pruned conflict") {
		t.Fatalf("conflicting group was reported as removed: %q", logs.String())
	}
}

func TestCaptureSucceedsWhenPruneFails(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected prune failure")
	oldHook := pruneEvidenceStagedHook
	pruneEvidenceStagedHook = func(_ *fsq.DeliveryRoot, _ string, index int) error {
		if index == 0 {
			return injected
		}
		return nil
	}
	t.Cleanup(func() { pruneEvidenceStagedHook = oldHook })
	var logs bytes.Buffer
	oldWriter := retentionLogger.Writer()
	retentionLogger.SetOutput(&logs)
	t.Cleanup(func() { retentionLogger.SetOutput(oldWriter) })
	next := input
	next.EventID = "capture-survives-prune-failure"
	next.Words = "new owner words must survive housekeeping"
	next.ObservedAt = input.ObservedAt.Add(2 * time.Second)
	// No budget: a slow runner that spends the 200 ms capture budget defers
	// pruning without a log line (macOS CI run 50248478877), and this test
	// covers a failed record, not a deferred pass.
	result, err := captureTerminalWithPruneBudget(root, next, 0)
	if err != nil || !result.Captured || result.Pruned != 0 {
		t.Fatalf("capture with failed housekeeping = %#v, %v", result, err)
	}
	record, err := Lookup(root, root.Base(), next.EventID)
	if err != nil || !record.Verify().OwnerVerified {
		t.Fatalf("new capture was not durable and verified: %#v, %v", record, err)
	}
	for _, path := range []string{inbox, sent} {
		if got := readPruneBytes(t, root, path); !bytes.Equal(got, original) {
			t.Fatalf("failed prune did not restore %s", path)
		}
	}
	if !strings.Contains(logs.String(), injected.Error()) || !strings.Contains(logs.String(), next.EventID) {
		t.Fatalf("best-effort prune failure was not visible: %q", logs.String())
	}
}

func TestPruneEvidenceLimitsOneRecordPerTransaction(t *testing.T) {
	root, cfg, input, _, _, _ := duplicatePruneFixture(t)
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	second := input
	second.EventID = "second-expired-record"
	second.Words = "second expired owner record"
	second.ObservedAt = input.ObservedAt.Add(100 * time.Millisecond)
	if result, err := CaptureTerminal(root, second); err != nil || !result.Captured {
		t.Fatalf("second capture = %#v, %v", result, err)
	}
	ids := make([]string, 0, 2)
	for range 2 {
		paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(3*time.Second), "", false, nil)
		if err != nil || len(paths) == 0 {
			t.Fatalf("bounded prune = %v, %v", paths, err)
		}
		id := strings.TrimSuffix(filepath.Base(paths[0]), ".md")
		for _, path := range paths[1:] {
			if other := strings.TrimSuffix(filepath.Base(path), ".md"); other != id {
				t.Fatalf("one transaction mixed record IDs %s and %s", id, other)
			}
		}
		ids = append(ids, id)
	}
	if ids[0] == ids[1] {
		t.Fatalf("two transactions selected the same record %s", ids[0])
	}
	if paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(3*time.Second), "", false, nil); err != nil || len(paths) != 0 {
		t.Fatalf("prune after bounded transactions = %v, %v", paths, err)
	}
}

func TestCaptureRetriesBusyEvidenceLock(t *testing.T) {
	root, _, _, input := captureFixture(t)
	locked := make(chan struct{})
	release := make(chan struct{})
	holderDone := make(chan error, 1)
	go func() {
		holderDone <- WithOwnerEvidenceLock(root, func() error {
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked
	time.AfterFunc(100*time.Millisecond, func() { close(release) })
	input.EventID = "capture-after-busy-lock"
	input.Words = "owner input after a busy lock"
	result, err := CaptureTerminal(root, input)
	if err != nil || !result.Captured {
		t.Fatalf("capture after lock retry = %#v, %v", result, err)
	}
	if err := <-holderDone; err != nil {
		t.Fatal(err)
	}
}

func TestPruneRealRemovalErrorIsNotCounted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not force removal failures on Windows")
	}
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	oldStagedHook := pruneEvidenceStagedHook
	pruneEvidenceStagedHook = func(directory *fsq.DeliveryRoot, _ string, index int) error {
		if index == 1 {
			return os.Chmod(directory.Base(), 0o500)
		}
		return nil
	}
	t.Cleanup(func() { pruneEvidenceStagedHook = oldStagedHook })
	oldRemoveHook := pruneEvidenceRemoveHook
	pruneEvidenceRemoveHook = func(directory *fsq.DeliveryRoot, _ string, index int, remove func() error) error {
		err := remove()
		if index == 1 {
			if restoreErr := os.Chmod(directory.Base(), 0o700); restoreErr != nil {
				return restoreErr
			}
		}
		return err
	}
	t.Cleanup(func() { pruneEvidenceRemoveHook = oldRemoveHook })
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root.Base(), filepath.Dir(sent)), 0o700) })
	paths, err := pruneEvidence(root, cfg, input.ObservedAt.Add(2*time.Second), "", false, nil)
	if err == nil {
		t.Fatal("real directory removal failure was ignored")
	}
	if len(paths) != 1 || paths[0] != inbox {
		t.Fatalf("real removal failure reported paths %v", paths)
	}
	if got := readPruneBytes(t, root, sent); !bytes.Equal(got, original) {
		t.Fatal("real removal failure did not restore the original")
	}
}

func TestPruneRemovalFailureRestoresRemainingCopies(t *testing.T) {
	root, cfg, input, inbox, sent, original := duplicatePruneFixture(t)
	injected := errors.New("injected removal failure")
	oldHook := pruneEvidenceRemoveHook
	pruneEvidenceRemoveHook = func(_ *fsq.DeliveryRoot, _ string, index int, remove func() error) error {
		if index == 0 {
			return injected
		}
		return remove()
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
	pruneEvidenceRemoveHook = func(_ *fsq.DeliveryRoot, _ string, index int, remove func() error) error {
		if index == 1 {
			return injected
		}
		return remove()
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
	pruneEvidenceRemoveHook = func(directory *fsq.DeliveryRoot, _ string, index int, remove func() error) error {
		if index == 0 {
			if _, err := directory.WriteFileAtomic(".", filepath.Base(inbox), newDelivery, 0o600); err != nil {
				return err
			}
			return injected
		}
		return remove()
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
	pruneEvidenceRemoveHook = func(_ *fsq.DeliveryRoot, _ string, _ int, remove func() error) error {
		if calls.Add(1) == 1 {
			close(entered)
			<-secondDone
		}
		return remove()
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
