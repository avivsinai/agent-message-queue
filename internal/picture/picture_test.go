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
	root := openPictureRoot(t, queue)
	refs, err := Store(root, "alice", "2026-01-01T00-00-00.000Z_pid1_a", pictures)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || strings.Contains(BodyLines(refs), dir) || strings.Count(BodyLines(refs), "[image: agents/alice/remote-files/") != 2 {
		t.Fatalf("refs or body lines invalid: %#v %q", refs, BodyLines(refs))
	}
	for i, ref := range refs {
		data, err := os.ReadFile(filepath.Join(queue, filepath.FromSlash(ref.Ref)))
		if err != nil || !bytes.Equal(data, pictures[i].Bytes) {
			t.Fatalf("stored bytes differ for picture %d: %v", i, err)
		}
	}
}

func TestValidateRejectsIncompletePNG(t *testing.T) {
	valid := imageBytes(t, "png", 2, 3)
	for _, tc := range []struct {
		name, code string
		data       []byte
	}{
		{"truncated", "decode", valid[:len(valid)-1]},
		{"trailing", "trailing", append(append([]byte(nil), valid...), 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeSource(t, dir, "input.png", tc.data)
			_, err := Validate(dir, []string{path})
			if err == nil || refusalCode(t, err) != tc.code {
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
