//go:build unix

package picture

import (
	"encoding/binary"
	"testing"
)

func TestValidateRefusesWebPWithoutDecoder(t *testing.T) {
	for _, kind := range []string{"VP8 ", "VP8L", "VP8X"} {
		t.Run(kind, func(t *testing.T) {
			// The former 30-byte header stubs must not pass as pictures.
			data := make([]byte, 30)
			copy(data[:4], "RIFF")
			binary.LittleEndian.PutUint32(data[4:8], uint32(len(data)-8))
			copy(data[8:12], "WEBP")
			copy(data[12:16], kind)
			binary.LittleEndian.PutUint32(data[16:20], 10)
			switch kind {
			case "VP8 ":
				copy(data[23:26], []byte{0x9d, 0x01, 0x2a})
			case "VP8L":
				data[20] = 0x2f
			}
			dir := t.TempDir()
			path := writeSource(t, dir, "header.webp", data)
			_, err := Validate(dir, []string{path})
			if err == nil || refusalCode(t, err) != "type" {
				t.Fatalf("WebP error = %v, want type refusal", err)
			}
		})
	}
}
