//go:build unix

package picture

import (
	"encoding/binary"
	"fmt"
	"testing"
)

// Fixed headers exercise WebP sniffing and dimensions without a binary
// fixture or a viewing tool.
func TestValidateWebPHeaders(t *testing.T) {
	for _, tc := range []struct {
		chunk  string
		fill   func([]byte)
		width  int
		height int
	}{
		{"VP8 ", func(data []byte) {
			copy(data[23:26], []byte{0x9d, 0x01, 0x2a})
			binary.LittleEndian.PutUint16(data[26:28], 2)
			binary.LittleEndian.PutUint16(data[28:30], 3)
		}, 2, 3},
		{"VP8L", func(data []byte) {
			data[20] = 0x2f
			bits := uint32(1) | uint32(2)<<14
			binary.LittleEndian.PutUint32(data[21:25], bits)
		}, 2, 3},
		{"VP8X", func(data []byte) {
			data[24] = 1
			data[27] = 2
		}, 2, 3},
	} {
		t.Run(fmt.Sprintf("%q", tc.chunk), func(t *testing.T) {
			data := make([]byte, 30)
			copy(data[0:4], "RIFF")
			binary.LittleEndian.PutUint32(data[4:8], uint32(len(data)-8))
			copy(data[8:12], "WEBP")
			copy(data[12:16], tc.chunk)
			tc.fill(data)
			dir := t.TempDir()
			path := writeSource(t, dir, "fixed.webp", data)
			pictures, err := Validate(dir, []string{path})
			if err != nil {
				t.Fatal(err)
			}
			if len(pictures) != 1 || pictures[0].Width != tc.width || pictures[0].Height != tc.height || pictures[0].MIME != "image/webp" {
				t.Fatalf("WebP metadata = %#v", pictures)
			}
		})
	}
}
