package instruction

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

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

func TestApplyReportsOwnerInboxCommitInArchive(t *testing.T) {
	fixture, input := newLifecycleRecord(t, "complete the exact owner instruction\n")
	archive := filepath.Join(filepath.Dir(fixture.path), "meta", "session-archive", filepath.Base(fixture.path), "20261225T000000.000000000Z")
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	// The session moves into its archive right after the action is committed
	// to the owner inbox, as a concurrent amq session remove can do.
	moved := false
	fixture.root.SetSyncDirFaultForTest(func(dir string) error {
		if !moved && filepath.ToSlash(dir) == "agents/"+thread.HumanHandle+"/inbox/new" {
			moved = true
			return os.Rename(fixture.path, archive)
		}
		return nil
	})
	action := newTestAction(ActionPromote, "lead", input.EventID)
	action.Kind = TypeInstruction
	_, _, _, err := Apply(fixture.root, action)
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
