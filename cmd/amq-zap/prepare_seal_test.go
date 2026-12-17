//go:build darwin || linux

package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func TestVerifyParkedRootSealRefusesChangedPortableEntry(t *testing.T) {
	one, err := (format.Message{Header: format.Header{ID: "one", From: "alice", To: []string{"bob"}, Thread: "work/test", Created: "2026-01-01T00:00:00Z"}, Body: "one"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sealed, _, err := zapstate.Read(bytes.NewReader(buildRootArchive(t, "proj", "aabbccddeeff00112233445566778899", map[string][]byte{"agents/alice/outbox/sent/one.md": one})), nil, zapstate.Classify)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyParkedRootSeal(sealed, sealed); err != nil {
		t.Fatal(err)
	}
	changed := *sealed
	changed.Entries = append([]zapstate.Entry(nil), sealed.Entries...)
	changed.Entries[0].SHA256 = strings.Repeat("0", 64)
	if err := verifyParkedRootSeal(&changed, sealed); err == nil || !strings.Contains(err.Error(), "PARKED_DIVERGED") {
		t.Fatalf("changed parked entry error = %v", err)
	}
}

func TestVerifySealedArtifactsAuthenticatesRootEvidence(t *testing.T) {
	root := t.TempDir()
	c, err := fsq.OpenDeliveryRoot(root, mustSnapshot(t, root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	tx := strings.Repeat("a", 32)
	archive := buildRootArchive(t, "proj", "aabbccddeeff00112233445566778899", map[string][]byte{"meta/display-aliases.json": displayAliasBytes()})
	put(t, filepath.Join(root, "seal-"+tx, "root"), archive)
	digest := fmt.Sprintf("%x", sha256.Sum256(archive))
	seal := &zaptx.SourceSeal{Tx: tx, Artifacts: []zaptx.Artifact{{Name: "root", Size: int64(len(archive)), SHA256: digest}}}
	manifest, err := verifySealedArtifacts(c, seal)
	if err != nil || len(manifest.Entries) != 1 || manifest.Entries[0].Path != "meta/display-aliases.json" {
		t.Fatalf("manifest=%+v err=%v", manifest, err)
	}
	put(t, filepath.Join(root, "seal-"+tx, "root"), append(archive, 0))
	if _, err := verifySealedArtifacts(c, seal); err == nil || !strings.Contains(err.Error(), "PARKED_DIVERGED") {
		t.Fatalf("tampered retained artifact error = %v", err)
	}
}
