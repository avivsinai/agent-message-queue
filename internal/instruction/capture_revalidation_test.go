package instruction

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestCaptureUsesWakeClassWithoutChangingOwnerProofBytes(t *testing.T) {
	for _, inputWords := range []string{
		"\ufeff \n" + harness.Doorbell,
		" \n" + harness.Doorbell,
		"\ufeff\n" + harness.FallbackDoorbell,
		"<task-notification>\n" + harness.Doorbell + "\n</task-notification>",
	} {
		root, _, _, input := captureFixture(t)
		input.Words = inputWords
		got, err := CaptureTerminal(root, input)
		if err != nil || got.Captured || got.Reason != "amq_wake_notice" {
			t.Fatalf("prompt envelope %q: capture = %#v, %v", inputWords, got, err)
		}
		if _, err := Lookup(root, "", input.EventID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("wake envelope became evidence: %v", err)
		}
	}

	// Native source metadata and CRLF/BOM whitespace are part of the proof.
	// Classification for comparison must not rewrite the body being attested.
	root, _, _, input := captureFixture(t)
	input.Words = "source_native_text=hook-proof\r\n\ufeff	Owner words with a trailing space "
	input.SourceBodySHA256 = Digest(input.Words)
	got, err := CaptureTerminal(root, input)
	if err != nil || !got.Captured {
		t.Fatalf("metadata-bearing owner input = %#v, %v", got, err)
	}
	stored, err := Lookup(root, "", input.EventID)
	if err != nil || stored.Words != input.Words || !stored.Verify().OwnerVerified {
		t.Fatalf("read-back = %#v, verification = %#v, %v", stored, stored.Verify(), err)
	}
	if stored.Capture.BodySHA256 != Digest(input.Words) || stored.Capture.BodySHA256 == Digest("Owner words with a trailing space ") {
		t.Fatalf("source body proof = %#v", stored.Capture)
	}
}

func TestDeleteTimeRechecksBodyHeaderAndFileIdentity(t *testing.T) {
	for _, tc := range []string{"body", "header", "same file"} {
		t.Run(tc, func(t *testing.T) {
			root, _, _, input := captureFixture(t)
			input.Words = "exact retained words"
			if _, err := CaptureTerminal(root, input); err != nil {
				t.Fatal(err)
			}
			path := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
			header, err := format.ReadHeaderFileRoot(root, filepath.Join(path, input.EventID+".md"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := root.WriteFileAtomic(path, "other.md", []byte("not an owner message"), 0o600); err != nil {
				t.Fatal(err)
			}
			other, err := root.Stat(filepath.Join(path, "other.md"))
			if err != nil {
				t.Fatal(err)
			}
			original, err := root.Stat(filepath.Join(path, input.EventID+".md"))
			if err != nil {
				t.Fatal(err)
			}
			body, identity := input.Words, original
			switch tc {
			case "body":
				body = "the body changed after selection"
			case "header":
				header.Priority = format.PriorityUrgent
			case "same file":
				identity = other
			}
			err = withCapturePath(root, false, func(directory *fsq.DeliveryRoot) error {
				return unchangedEvidenceFile(directory, input.EventID+".md", header, body, nil, identity)
			}, "agents", thread.HumanHandle, "outbox", "sent")
			if err == nil {
				t.Fatal("changed delete candidate passed revalidation")
			}
			if _, err := root.Stat(filepath.Join(path, input.EventID+".md")); err != nil {
				t.Fatalf("a failed recheck deleted evidence: %v", err)
			}
		})
	}
}

func TestCaptureHistoryKeepsAnUnreadableRecord(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not make a file unreadable on Windows")
	}
	root, _, _, _ := captureFixture(t)
	if err := fsq.EnsureAgentDirs(root.Base(), thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxCur)
	const name = "unreadable-owner-history.md"
	if _, err := root.WriteFileAtomic(dir, name, []byte("message bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	fullPath := filepath.Join(root.Base(), dir, name)
	if err := os.Chmod(fullPath, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(fullPath, 0o600) })
	if _, err := format.ReadMessageFileRoot(root, filepath.Join(dir, name)); err == nil {
		t.Skip("the test process can read a mode-000 file")
	}
	keepIDs, keepFiles, err := CaptureHistoryIDs(root)
	if err != nil {
		t.Fatal(err)
	}
	if !keepIDs["unreadable-owner-history"] || !keepFiles[name] {
		t.Fatalf("unreadable history was not retained: IDs=%v files=%v", keepIDs, keepFiles)
	}
}

func TestCaptureHistoryRetainsLifecycleMessagesByFilenameAndID(t *testing.T) {
	root, _, _, _ := captureFixture(t)
	if err := fsq.EnsureAgentDirs(root.Base(), thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	// Lifecycle actions are events on the ordinary owner thread. They can reach
	// history in an inbox as well as an outbox, without another referenced copy.
	message := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "lifecycle-inbox-record",
		From: "lead", To: []string{thread.HumanHandle}, Thread: CaptureThread, Kind: format.KindEvent,
		Context: map[string]any{LifecycleContext: map[string]any{"state": StateDone}}}, Body: "completed"}
	data, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxInboxCur)
	if _, err := root.WriteFileAtomic(dir, message.Header.ID+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	keepIDs, keepFiles, err := CaptureHistoryIDs(root)
	if err != nil {
		t.Fatal(err)
	}
	if !keepIDs[message.Header.ID] || !keepFiles[message.Header.ID+".md"] {
		t.Fatalf("lifecycle was not retained by ID and filename: IDs=%v files=%v", keepIDs, keepFiles)
	}
}

func TestLookupAcceptsNativeEvidenceOnlyFromOwnerOutbox(t *testing.T) {
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur} {
		t.Run(string(leaf), func(t *testing.T) {
			fixture := newOwnerFixture(t, format.KindEvent, "hand-written native-shaped evidence\n")
			fixture.capture(t)
			initial, err := Lookup(fixture.root, "", testMessageID)
			if err != nil || !initial.Verify().OwnerVerified {
				t.Fatalf("positive outbox control = %#v, %v", initial, err)
			}
			sent := filepath.Join("agents", thread.HumanHandle, "outbox", "sent", testMessageID+".md")
			capturedBytes, err := fixture.root.ReadRegularNoFollow(sent)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(fixture.path, sent)); err != nil {
				t.Fatal(err)
			}
			if err := fixture.root.EnsureAgentDir(thread.HumanHandle, leaf); err != nil {
				t.Fatal(err)
			}
			rel := filepath.Join("agents", thread.HumanHandle, string(leaf), testMessageID+".md")
			fixture.write(t, filepath.Dir(rel), capturedBytes)
			record, err := Lookup(fixture.root, "", testMessageID)
			if !errors.Is(err, ErrInvalidProof) || record.Verify().OwnerVerified {
				t.Fatalf("inbox evidence = %#v, verification = %#v, %v", record, record.Verify(), err)
			}
		})
	}
}

func TestCaptureRejectsFutureObservationBeforeWriting(t *testing.T) {
	root, _, _, input := captureFixture(t)
	input.Words = "future capture must not become unknown evidence"
	input.ObservedAt = time.Now().UTC().Add(time.Hour)
	captured, err := CaptureTerminal(root, input)
	if err == nil || captured.Captured {
		t.Fatalf("future capture = %#v, %v", captured, err)
	}
	if _, err := Lookup(root, "", input.EventID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("future capture left evidence on disk: %v", err)
	}
}

// Regression from CI run 48481830995: fallback wake prefixes must not
// suppress a visible skip when typed owner text follows them.
func TestHasInjectedWakeLineKeepsExactWakeQuiet(t *testing.T) {
	wrapped := "<task-notification>\n" + harness.Doorbell + "\n</task-notification>"
	wrappedFallback := "<task-notification>\n" + harness.FallbackDoorbell + "\n</task-notification>"
	for _, words := range []string{harness.Doorbell, harness.LegacyDoorbell, harness.FallbackDoorbell, ": " + harness.FallbackDoorbell, wrapped, wrappedFallback} {
		if HasInjectedWakeLine(words) {
			t.Fatalf("ordinary wake %q was reported as typed input", words)
		}
	}
	for _, words := range []string{"owner words\n" + harness.Doorbell, harness.Doorbell + "\nowner words", harness.Doorbell + " owner words", harness.FallbackDoorbell + "\nowner words"} {
		if !HasInjectedWakeLine(words) {
			t.Fatalf("wake-adjacent owner input was not classified for a visible skip: %q", words)
		}
	}
}

// Main added the fixed Pi urgent-steer line; it is transport text, not an owner prompt.
func TestCaptureSkipsUrgentSteerInput(t *testing.T) {
	for _, test := range []struct {
		name, words, reason string
	}{
		{name: "exact", words: harness.UrgentSteerLine, reason: "amq_wake_notice"},
		{name: "then owner text", words: harness.UrgentSteerLine + "\nowner words", reason: "amq_injected_input"},
		{name: "after owner text", words: "owner words\r\n" + harness.UrgentSteerLine, reason: "amq_injected_input"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, _, _, input := captureFixture(t)
			input.Words = test.words
			input.SourceBodySHA256 = Digest(input.Words)
			captured, err := CaptureTerminal(root, input)
			if err != nil || captured.Captured || captured.Reason != test.reason {
				t.Fatalf("urgent steer capture = %#v, %v", captured, err)
			}
			if _, err := Lookup(root, "", input.EventID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("urgent steer text created owner evidence: %v", err)
			}
		})
	}
}

func TestCaptureRejectsPrefixedSubmitEnvelopes(t *testing.T) {
	const envelope = "<cross-session-message from=\"peer\">\nagent words\n</cross-session-message>"
	for _, prefix := range []string{" ", "\r\n", "\ufeff", "\ufeff "} {
		t.Run(fmt.Sprintf("prefix_%q", prefix), func(t *testing.T) {
			root, _, _, input := captureFixture(t)
			input.Words = prefix + envelope
			input.SourceBodySHA256 = Digest(input.Words)
			captured, err := CaptureTerminal(root, input)
			if err != nil || captured.Captured || captured.Reason != "amq_injected_input" {
				t.Fatalf("prefixed envelope = %#v, %v", captured, err)
			}
			if _, err := Lookup(root, "", input.EventID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("prefixed injection wrote evidence: %v", err)
			}
		})
	}
}
