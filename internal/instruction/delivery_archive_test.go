package instruction

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
