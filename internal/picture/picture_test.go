//go:build unix

package picture

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func pngChunk(kind string, payload []byte) []byte {
	data := make([]byte, 12+len(payload))
	binary.BigEndian.PutUint32(data[:4], uint32(len(payload)))
	copy(data[4:8], kind)
	copy(data[8:], payload)
	binary.BigEndian.PutUint32(data[len(data)-4:], crc32.ChecksumIEEE(data[4:len(data)-4]))
	return data
}

func insertPNGChunk(data, chunk []byte) []byte {
	offset := len(data) - 12
	return append(append(append([]byte(nil), data[:offset]...), chunk...), data[offset:]...)
}

func jpegSegment(marker byte, payload []byte) []byte {
	data := append([]byte{0xff, marker, 0, 0}, payload...)
	binary.BigEndian.PutUint16(data[2:4], uint16(len(payload)+2))
	return data
}

func insertJPEGAfterSOI(data, segment []byte) []byte {
	return append(append(append([]byte(nil), data[:2]...), segment...), data[2:]...)
}

func jfifHeader() []byte {
	payload := make([]byte, 14)
	copy(payload, "JFIF\x00\x01\x02\x00\x00\x01\x00\x01")
	return payload
}

func webPHeader(kind string) []byte {
	data := make([]byte, 30)
	copy(data[:4], "RIFF")
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(data)-8))
	copy(data[8:12], "WEBP")
	copy(data[12:16], kind)
	binary.LittleEndian.PutUint32(data[16:20], 10)
	return data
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
	if len(refs) != 2 || strings.Contains(BodyLines(refs), dir) || strings.Count(BodyLines(refs), "[image: agents/user/remote-files/") != 2 {
		t.Fatalf("refs or body lines invalid: %#v %q", refs, BodyLines(refs))
	}
	if err := Publish(root, refs); err != nil {
		t.Fatal(err)
	}
	for i, ref := range refs {
		data, err := os.ReadFile(filepath.Join(queue, filepath.FromSlash(ref.Ref)))
		if err != nil || !bytes.Equal(data, pictures[i].Bytes) {
			t.Fatalf("stored bytes differ for picture %d: %v", i, err)
		}
	}
}

func TestValidateJPEGApplicationHeaders(t *testing.T) {
	valid := imageBytes(t, "jpeg", 2, 3)
	adobe := make([]byte, 12)
	copy(adobe, "Adobe")
	for name, segment := range map[string][]byte{
		"JFIF APP0":   jpegSegment(0xe0, jfifHeader()),
		"Adobe APP14": jpegSegment(0xee, adobe),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeSource(t, dir, "input.jpg", insertJPEGAfterSOI(valid, segment))
			pictures, err := Validate(dir, []string{path})
			if err != nil || len(pictures) != 1 {
				t.Fatalf("valid application header refused: %v", err)
			}
		})
	}
}

func TestStoreStagesOutsideHistoryCleanup(t *testing.T) {
	dir := t.TempDir()
	path := writeSource(t, dir, "one.png", imageBytes(t, "png", 1, 1))
	pictures, err := Validate(dir, []string{path})
	if err != nil {
		t.Fatal(err)
	}
	queue := t.TempDir()
	root := openPictureRoot(t, queue)
	refs, err := Store(root, "alice", "2026-01-01T00-00-00.000Z_pid1_a", pictures)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(queue, filepath.FromSlash(refs[0].Ref))); !os.IsNotExist(err) {
		t.Fatalf("picture published before message commit: %v", err)
	}
	candidates, err := fsq.FindHistoryFiles(queue, time.Time{}, 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 {
		t.Fatalf("in-flight picture entered history cleanup: %#v", candidates)
	}
	if err := Publish(root, refs); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(queue, filepath.FromSlash(refs[0].Ref))); err != nil {
		t.Fatalf("published picture missing: %v", err)
	}
}

func TestValidateFullJPEG(t *testing.T) {
	valid := imageBytes(t, "jpeg", 2, 3)
	comAfterScan := append(append([]byte(nil), valid[:len(valid)-2]...), []byte{0xff, 0xfe, 0x00, 0x03, 0x00}...)
	comAfterScan = append(comAfterScan, valid[len(valid)-2:]...)
	trailing := append(append([]byte(nil), valid...), 1, 0xff, 0xd9)
	truncatedScan := append(append([]byte(nil), valid[:len(valid)-3]...), valid[len(valid)-2:]...)
	if err := validateJPEGEnvelope(insertJPEGAfterSOI(valid, []byte{0xff, 0x00, 0x00, 0x04, 'x', 'x'})); err == nil {
		t.Fatal("FF00 after SOI accepted by the marker walker")
	}
	for _, tc := range []struct {
		name, code string
		data       []byte
	}{
		{"COM after scan", "metadata", comAfterScan},
		{"JFIF thumbnail", "metadata", insertJPEGAfterSOI(valid, jpegSegment(0xe0, append(jfifHeader()[:12], 1, 0)))},
		{"wrong APP0", "metadata", insertJPEGAfterSOI(valid, jpegSegment(0xe0, nil))},
		{"trailing ending in EOI", "trailing", trailing},
		{"two joined files", "trailing", append(append([]byte(nil), valid...), valid...)},
		{"scan cut before EOI", "decode", truncatedScan},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeSource(t, dir, "input.jpg", tc.data)
			_, err := Validate(dir, []string{path})
			if err == nil || refusalCode(t, err) != tc.code {
				t.Fatalf("error = %v, want %s", err, tc.code)
			}
		})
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
		{"metadata", "metadata", insertPNGChunk(valid, pngChunk("tEXt", []byte("key\x00value")))},
		{"gAMA extra bytes", "metadata", insertPNGChunk(valid, pngChunk("gAMA", make([]byte, 7000)))},
		{"data after zlib stream", "trailing", insertPNGChunk(valid, pngChunk("IDAT", []byte{0}))},
		{"WebP VP8", "type", webPHeader("VP8 ")},
		{"WebP VP8L", "type", webPHeader("VP8L")},
		{"WebP VP8X", "type", webPHeader("VP8X")},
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

func TestValidateRefusesDecodedSizeBeforeDecode(t *testing.T) {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[:4], 6300)
	binary.BigEndian.PutUint32(ihdr[4:8], 6300)
	ihdr[8], ihdr[9] = 16, 6
	var compressed bytes.Buffer
	writer := zlib.NewWriter(&compressed)
	_, _ = writer.Write([]byte{0})
	_ = writer.Close()
	data := append([]byte{137, 80, 78, 71, 13, 10, 26, 10}, pngChunk("IHDR", ihdr)...)
	data = append(data, pngChunk("IDAT", compressed.Bytes())...)
	data = append(data, pngChunk("IEND", nil)...)
	dir := t.TempDir()
	path := writeSource(t, dir, "large.png", data)
	_, err := Validate(dir, []string{path})
	if err == nil || refusalCode(t, err) != "decoded_size" {
		t.Fatalf("error = %v, want decoded_size", err)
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
