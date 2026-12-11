package instruction

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	paths, err := pruneEvidence(root, cfg, input.ObservedAt, "", false, nil)
	if err == nil || len(paths) != 0 {
		t.Fatalf("conflicting recovery = %v, %v", paths, err)
	}
	if got := readPruneBytes(t, root, sent); !bytes.Equal(got, original) {
		t.Fatal("recovery conflict replaced the original")
	}
	if got := readPruneBytes(t, root, stage); string(got) != "conflicting staged bytes" {
		t.Fatal("recovery conflict removed the staged copy")
	}
}
