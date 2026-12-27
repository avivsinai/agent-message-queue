package instruction

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestDeliverToInboxesReportsCommitInArchive(t *testing.T) {
	base := t.TempDir()
	rootPath := filepath.Join(base, "demo")
	if err := fsq.EnsureRootDirs(rootPath); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(rootPath, "alpha"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	archive := filepath.Join(base, "meta", "session-archive", "demo", "20261225T000000.000000000Z")
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	moved := false
	root.SetSyncDirFaultForTest(func(string) error {
		if !moved {
			moved = true
			return os.Rename(rootPath, archive)
		}
		return nil
	})
	msg := format.Message{Header: format.Header{Schema: format.CurrentSchema,
		ID: "2026-01-02T03-04-09.000Z_pid77_archive1", From: "alpha", To: []string{"alpha"},
		Thread: "p2p/alpha__user", Created: "2026-01-02T03:04:09Z", Kind: format.KindStatus,
	}, Body: "late\n"}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	_, err = DeliverToInboxes(root, []string{"alpha"}, msg.Header.ID+".md", data)
	var archived *DeliveredToArchiveError
	if !errors.As(err, &archived) || archived.MessageID != msg.Header.ID || archived.ArchivePath != archive {
		t.Fatalf("archive delivery error = %#v, %v", archived, err)
	}
	if exitcode.GetExitCode(err) != exitcode.ExitActionRequired {
		t.Fatalf("archive delivery exit = %d", exitcode.GetExitCode(err))
	}
	if _, err := os.Stat(filepath.Join(archive, "agents", "alpha", "inbox", "new", msg.Header.ID+".md")); err != nil {
		t.Fatalf("committed archive message: %v", err)
	}
}

// A send that reached its first recipient before the second failed is still
// reported as in the archive when its session moved there during the send.
func TestDeliverToInboxesPartlyCommittedInArchiveIsReported(t *testing.T) {
	base := t.TempDir()
	rootPath := filepath.Join(base, "demo")
	if err := fsq.EnsureRootDirs(rootPath); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"alpha", "bravo"} {
		if err := fsq.EnsureAgentDirs(rootPath, agent); err != nil {
			t.Fatal(err)
		}
	}
	id := "2026-01-02T03-04-09.000Z_pid77_partial1"
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	msg := format.Message{Header: format.Header{Schema: format.CurrentSchema,
		ID: id, From: "alpha", To: []string{"alpha", "bravo"},
		Thread: "group/demo", Created: "2026-01-02T03:04:09Z", Kind: format.KindStatus,
	}, Body: "earlier\n"}
	earlier, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	msg.Body = "partial\n"
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	// bravo already holds an earlier copy with this ID, the same size and
	// another body, so its delivery fails after alpha's delivery committed.
	if _, err := fsq.DeliverToInbox(root, "bravo", id+".md", earlier); err != nil || len(earlier) != len(data) {
		t.Fatalf("earlier copy for bravo: %v (%d bytes, want %d)", err, len(earlier), len(data))
	}
	archive := filepath.Join(base, "meta", "session-archive", "demo", "20261226T000000.000000000Z")
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	moved := false
	root.SetSyncDirFaultForTest(func(string) error {
		if !moved {
			moved = true
			return os.Rename(rootPath, archive)
		}
		return nil
	})
	_, err = DeliverToInboxes(root, []string{"alpha", "bravo"}, id+".md", data)
	var archived *DeliveredToArchiveError
	if !errors.As(err, &archived) || archived.ArchivePath != archive {
		t.Fatalf("partial archive delivery error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(archive, "agents", "alpha", "inbox", "new", id+".md")); statErr != nil {
		t.Fatalf("alpha's committed copy: %v (delivery error %v)", statErr, err)
	}
}

// A delivery that committed but could not sync its inbox is still reported as
// in the archive when its session moved there during the delivery.
func TestDeliverToExistingInboxCommittedWithoutSyncInArchiveIsReported(t *testing.T) {
	base := t.TempDir()
	rootPath := filepath.Join(base, "demo")
	if err := fsq.EnsureRootDirs(rootPath); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(rootPath, "alpha"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	archive := filepath.Join(base, "meta", "session-archive", "demo", "20261226T000000.000000000Z")
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	moved := false
	root.SetSyncDirFaultForTest(func(dir string) error {
		switch {
		case !moved:
			moved = true
			return os.Rename(rootPath, archive)
		case filepath.Base(dir) == "new":
			return errors.New("sync failed")
		}
		return nil
	})
	id := "2026-01-02T03-04-09.000Z_pid77_unsynced1"
	msg := format.Message{Header: format.Header{Schema: format.CurrentSchema,
		ID: id, From: "alpha", To: []string{"alpha"},
		Thread: "p2p/alpha__user", Created: "2026-01-02T03:04:09Z", Kind: format.KindStatus,
	}, Body: "unsynced\n"}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	_, err = DeliverToExistingInbox(root, "alpha", id+".md", data)
	var archived *DeliveredToArchiveError
	if !errors.As(err, &archived) || archived.ArchivePath != archive {
		t.Fatalf("unsynced archive delivery error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(archive, "agents", "alpha", "inbox", "new", id+".md")); statErr != nil {
		t.Fatalf("committed copy: %v (delivery error %v)", statErr, err)
	}
}

// Review finding: PR #2944 review: a delivery that was refused before it
// wrote anything was reported as "message is in archive".
func TestDeliverToInboxesRefusedBeforeCommitIsNotInArchive(t *testing.T) {
	base := t.TempDir()
	rootPath := filepath.Join(base, "demo")
	if err := fsq.EnsureRootDirs(rootPath); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(rootPath, "alpha"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	archive := filepath.Join(base, "meta", "session-archive", "demo", "20261226T000000.000000000Z")
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(rootPath, archive); err != nil {
		t.Fatal(err)
	}
	msg := format.Message{Header: format.Header{Schema: format.CurrentSchema,
		ID: "2026-01-02T03-04-09.000Z_pid77_refused1", From: "alpha", To: []string{"alpha"},
		Thread: "p2p/alpha__user", Created: "2026-01-02T03:04:09Z", Kind: format.KindStatus,
	}, Body: "refused\n"}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	_, err = DeliverToInboxes(root, []string{"alpha"}, msg.Header.ID+".md", data)
	var archived *DeliveredToArchiveError
	if err == nil || errors.As(err, &archived) {
		t.Fatalf("refused delivery error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(archive, "agents", "alpha", "inbox", "new", msg.Header.ID+".md")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("refused delivery wrote the message: %v (delivery error %v)", statErr, err)
	}
}

// capturedSessionInstruction captures one owner instruction with the
// production writer in session demo of a fresh base, and returns the root
// path, the root and the action that promotes it.
func capturedSessionInstruction(t *testing.T) (string, *fsq.DeliveryRoot, Action) {
	t.Helper()
	base := t.TempDir()
	rootPath := filepath.Join(base, "demo")
	for _, dir := range []string{base, rootPath} {
		if err := fsq.EnsureRootDirs(dir); err != nil {
			t.Fatal(err)
		}
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	cfg := defaultCaptureConfig(root, "lead")
	cfg.Enabled, cfg.Harness = true, "claude"
	cfg.NativeSession, cfg.TargetID, cfg.Instance = "session-1", "cc-lead", "instance-1"
	if err := WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	input := TerminalInput{Harness: "claude", NativeSession: "session-1", Seat: "lead", TargetID: "cc-lead", Instance: "instance-1",
		EventID: testMessageID, Interactive: true, ObservedAt: time.Date(2026, 12, 9, 18, 0, 0, 0, time.UTC), Words: "complete the exact owner instruction\n"}
	if got, err := CaptureTerminal(root, input); err != nil || !got.Captured {
		t.Fatalf("capture = %#v, %v", got, err)
	}
	action := newTestAction(ActionPromote, "lead", input.EventID)
	action.Kind = TypeInstruction
	return rootPath, root, action
}

func TestApplyReportsOwnerInboxCommitInArchive(t *testing.T) {
	rootPath, root, action := capturedSessionInstruction(t)
	archive := filepath.Join(filepath.Dir(rootPath), "meta", "session-archive", "demo", "20261225T000000.000000000Z")
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	// The session moves into its archive right after the action is committed
	// to the owner inbox, as a concurrent amq session remove can do.
	moved := false
	root.SetSyncDirFaultForTest(func(dir string) error {
		if !moved && filepath.ToSlash(dir) == "agents/"+thread.HumanHandle+"/inbox/new" {
			moved = true
			return os.Rename(rootPath, archive)
		}
		return nil
	})
	_, _, _, err := Apply(root, action)
	committed, readErr := os.ReadDir(filepath.Join(archive, "agents", thread.HumanHandle, "inbox", "new"))
	if readErr != nil || len(committed) != 1 {
		t.Fatalf("owner inbox in archive = %v, %v", committed, readErr)
	}
	var archived *DeliveredToArchiveError
	if !errors.As(err, &archived) || archived.MessageID+".md" != committed[0].Name() || archived.ArchivePath != archive {
		t.Fatalf("lifecycle commit into archive = %#v, %v", archived, err)
	}
	if exitcode.GetExitCode(err) != exitcode.ExitActionRequired {
		t.Fatalf("lifecycle commit into archive exit = %d", exitcode.GetExitCode(err))
	}
}

func TestApplyReportsOwnerInboxCommitAfterRootMove(t *testing.T) {
	rootPath, root, action := capturedSessionInstruction(t)
	moved := filepath.Join(filepath.Dir(rootPath), "moved")
	// The root moves somewhere other than a session archive right after the
	// action is committed to the owner inbox, so the owner cannot see it.
	root.SetSyncDirFaultForTest(func(dir string) error {
		if _, err := os.Stat(moved); errors.Is(err, os.ErrNotExist) && filepath.ToSlash(dir) == "agents/"+thread.HumanHandle+"/inbox/new" {
			return os.Rename(rootPath, moved)
		}
		return nil
	})
	_, _, _, err := Apply(root, action)
	committed, readErr := os.ReadDir(filepath.Join(moved, "agents", thread.HumanHandle, "inbox", "new"))
	if readErr != nil || len(committed) != 1 {
		t.Fatalf("owner inbox after the move = %v, %v", committed, readErr)
	}
	var archived *DeliveredToArchiveError
	if !errors.Is(err, fsq.ErrDeliveryRootChanged) || errors.As(err, &archived) {
		t.Fatalf("lifecycle commit after root move = %v", err)
	}
}
