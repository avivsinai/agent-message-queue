package instruction

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestCaptureRejectsAMQInjectedInput(t *testing.T) {
	// OI-F1: native wake, submit, and second-endpoint stub forms are not owner input.
	for _, tc := range []struct{ name, words string }{
		{name: "native wake", words: "<cross-session-message channel=\"wake\">\namq drain --for-turn\n</cross-session-message>"},
		{name: "remote submit", words: "<cross-session-message channel=\"submit\">\nagent-provided Buzz answer\n</cross-session-message>"},
		{name: "second endpoint after cleared stub", words: "<cross-session-message channel=\"stub\">\nagent-provided continuation\n</cross-session-message>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _, _, input := captureFixture(t)
			input.Words = tc.words
			got, err := CaptureTerminal(root, input)
			if err != nil || got.Captured || got.Reason != "amq_injected_input" {
				t.Fatalf("capture = %#v, error = %v", got, err)
			}
			if _, err := Lookup(root, root.Base(), input.EventID); err == nil {
				t.Fatal("AMQ-injected text became a verified owner record")
			}
		})
	}
}

func TestCaptureSettingsRefuseSymlinkedDirectory(t *testing.T) {
	// OI-F3: even an alias inside the root must not replace the configured seat's directory.
	root, base, cfg, _ := captureFixture(t)
	if err := fsq.EnsureAgentDirs(base, "coder"); err != nil {
		t.Fatal(err)
	}
	extensions := filepath.Join(base, "agents", "lead", "extensions")
	if err := os.Rename(extensions, filepath.Join(base, "agents", "coder", "extensions")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../coder/extensions", extensions); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := ReadCaptureConfig(root, "lead"); err == nil {
		t.Fatal("a symlinked extensions directory changed the capture binding")
	}
	if err := WriteCaptureConfig(root, cfg); err == nil {
		t.Fatal("capture settings were written through a symlinked extensions directory")
	}
}

func TestCaptureNeverWritesThroughSymlinkedOutbox(t *testing.T) {
	// OI-F3: a read-back failure cannot excuse leaving the owner words in another seat's outbox.
	root, base, _, input := captureFixture(t)
	if err := fsq.EnsureAgentDirs(base, "coder"); err != nil {
		t.Fatal(err)
	}
	outbox := filepath.Join(base, "agents", thread.HumanHandle, "outbox")
	if err := os.Rename(outbox, outbox+"-real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../coder/outbox", outbox); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	input.Words = "must stay in the owner evidence outbox"
	_, _ = CaptureTerminal(root, input)
	escaped := filepath.Join(fsq.AgentOutboxSent(base, "coder"), input.EventID+".md")
	if _, err := os.Stat(escaped); !os.IsNotExist(err) {
		t.Fatalf("capture wrote through the outbox alias: %v", err)
	}
}

func TestCaptureDoesNotReplaceUnreadableSourceEvent(t *testing.T) {
	// OI-F2: a round-trip failure on an earlier commit must not make replay destructive.
	root, _, _, input := captureFixture(t)
	path := filepath.Join("agents", thread.HumanHandle, "outbox", "sent")
	broken := []byte("---json\n{")
	if _, err := root.WriteFileAtomic(path, input.EventID+".md", broken, 0o600); err != nil {
		t.Fatal(err)
	}
	input.Words = "a replay with matching source facts"
	if result, err := CaptureTerminal(root, input); err == nil || result.Captured {
		t.Fatalf("unreadable source was replaced: result = %#v, error = %v", result, err)
	}
	stored, err := root.ReadRegularNoFollow(filepath.Join(path, input.EventID+".md"))
	if err != nil || string(stored) != string(broken) {
		t.Fatalf("unreadable source changed: %q, %v", stored, err)
	}
}

func TestCaptureHeaderIndexSkipsUnrelatedUnreadableHistory(t *testing.T) {
	// OI-F5: unrelated history is header-scanned, not expanded and unresolved per capture.
	root, _, _, input := captureFixture(t)
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxCur)
	if _, err := root.WriteFileAtomic(dir, "unrelated-unreadable.md", []byte("---json\n{"), 0o600); err != nil {
		t.Fatal(err)
	}
	input.Words = "valid explicit terminal input"
	got, err := CaptureTerminal(root, input)
	if err != nil || !got.Captured {
		t.Fatalf("capture = %#v, error = %v", got, err)
	}
	if _, err := root.Stat(filepath.Join(dir, "unrelated-unreadable.md")); err != nil {
		t.Fatalf("unknown history was not retained: %v", err)
	}
}
