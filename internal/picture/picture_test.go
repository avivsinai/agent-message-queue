//go:build unix

package picture

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func imageBytes(t *testing.T, format string, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	var out bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&out, img)
	case "jpeg":
		err = jpeg.Encode(&out, img, nil)
	default:
		t.Fatalf("unsupported generated format %q", format)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func writeSource(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func refusalCode(t *testing.T, err error) string {
	t.Helper()
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("error = %v, want Refusal", err)
	}
	return refusal.Code
}

func TestValidateStoreTwoPicturesWithoutReopeningSources(t *testing.T) {
	dir := t.TempDir()
	first := writeSource(t, dir, "one.png", imageBytes(t, "png", 2, 3))
	second := writeSource(t, dir, "two.jpg", imageBytes(t, "jpeg", 4, 5))
	pictures, err := Validate(dir, []string{first, second})
	if err != nil {
		t.Fatal(err)
	}
	if len(pictures) != 2 || pictures[0].Width != 2 || pictures[0].Height != 3 || pictures[1].MIME != "image/jpeg" {
		t.Fatalf("validated pictures = %#v", pictures)
	}
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	queue := t.TempDir()
	if err := fsq.EnsureAgentDirs(queue, "alice"); err != nil {
		t.Fatal(err)
	}
	root := openPictureRoot(t, queue)
	refs, err := Store(root, "alice", "2026-01-01T00-00-00.000Z_pid1_a", pictures)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || strings.Contains(BodyLines(refs), dir) || strings.Count(BodyLines(refs), "[image: agents/alice/remote-files/") != 2 {
		t.Fatalf("refs or body lines invalid: %#v %q", refs, BodyLines(refs))
	}
	for i, ref := range refs {
		stored := filepath.Join(queue, filepath.FromSlash(ref.Ref))
		data, err := os.ReadFile(stored)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, pictures[i].Bytes) {
			t.Fatalf("stored bytes differ for picture %d", i)
		}
		info, err := os.Stat(stored)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("stored mode = %v, err=%v", info.Mode(), err)
		}
	}
	info, err := os.Stat(fsq.AgentRemoteFiles(queue, "alice"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("remote-files mode = %v, err=%v", info.Mode(), err)
	}
}

func TestStoreRollbackRemovesOnlyNewFiles(t *testing.T) {
	dir := t.TempDir()
	paths := []string{
		writeSource(t, dir, "one.png", imageBytes(t, "png", 1, 1)),
		writeSource(t, dir, "two.png", imageBytes(t, "png", 2, 2)),
	}
	pictures, err := Validate(dir, paths)
	if err != nil {
		t.Fatal(err)
	}
	queue := t.TempDir()
	if err := fsq.EnsureAgentDirs(queue, "alice"); err != nil {
		t.Fatal(err)
	}
	root := openPictureRoot(t, queue)
	const id = "2026-01-01T00-00-00.000Z_pid1_a"
	dirPath := fsq.AgentRemoteFiles(queue, "alice")
	if err := os.MkdirAll(dirPath, 0o700); err != nil {
		t.Fatal(err)
	}
	existingName := id + "_1_" + pictures[1].SHA256 + ".png"
	existingPath := filepath.Join(dirPath, existingName)
	if err := os.WriteFile(existingPath, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Store(root, "alice", id, pictures); refusalCode(t, err) != "store_write" {
		t.Fatalf("store error = %v", err)
	}
	firstPath := filepath.Join(dirPath, id+"_0_"+pictures[0].SHA256+".png")
	if _, err := os.Lstat(firstPath); !os.IsNotExist(err) {
		t.Fatalf("first stored file remains: %v", err)
	}
	data, err := os.ReadFile(existingPath)
	if err != nil || string(data) != "existing" {
		t.Fatalf("pre-existing collision changed: %q, %v", data, err)
	}
}

func TestAuthorizeRecipientPolicy(t *testing.T) {
	queue := t.TempDir()
	for _, handle := range []string{"claude", "blocked", "unknown", "missing"} {
		if err := fsq.EnsureAgentDirs(queue, handle); err != nil {
			t.Fatal(err)
		}
	}
	root := openPictureRoot(t, queue)
	for handle, model := range map[string]string{"claude": "anthropic/claude-sonnet-4-5", "blocked": "unsupported-model", "unknown": "mystery-model"} {
		rec := agentidentity.New(handle, "pi", "", time.Now())
		rec.Launch = &agentidentity.LaunchFacts{Model: model}
		if err := agentidentity.Publish(root, rec); err != nil {
			t.Fatal(err)
		}
	}
	const raw = "[image: agents/alice/remote-files/id_0_abc.png]"
	for _, tc := range []struct {
		name, handle, body, code string
		root                     *fsq.DeliveryRoot
		attachments              int
	}{
		{"inline reference is text only", "missing", "ordinary [image: agents/alice/remote-files/id.png] text", "", root, 0},
		{"owner", "user", raw, "", nil, 0},
		{"known family", "claude", raw, "", root, 0},
		{"attachment known family", "claude", "", "", root, 1},
		{"unsupported raw", "blocked", raw, "recipient_unknown", root, 0},
		{"unsupported attachment", "blocked", "", "recipient_unknown", root, 1},
		{"unknown model", "unknown", raw, "recipient_unknown", root, 0},
		{"missing identity", "missing", raw, "recipient_unknown", root, 0},
		{"unresolved remote", "host/agent", raw, "recipient_unknown", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Authorize(tc.root, tc.handle, tc.body, tc.attachments)
			if tc.code == "" && err != nil {
				t.Fatalf("Authorize: %v", err)
			}
			if tc.code != "" && refusalCode(t, err) != tc.code {
				t.Fatalf("error = %v, want %s", err, tc.code)
			}
		})
	}
}

func openPictureRoot(t *testing.T, queue string) *fsq.DeliveryRoot {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(queue)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(queue, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}
