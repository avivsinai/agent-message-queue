package picture

import (
	"bytes"
	"encoding/binary"
	"image"
	"io"
)

func validateFullImage(mime string, data []byte) error {
	switch mime {
	case "image/png":
		if err := validatePNGChunks(data); err != nil {
			return err
		}
	case "image/jpeg":
		if err := validateJPEGEnvelope(data); err != nil {
			return err
		}
	}
	// Configuration and the pixel cap have already passed. Keep the reader
	// bounded as a second guard against expansion beyond the source limit.
	if _, _, err := image.Decode(io.LimitReader(bytes.NewReader(data), MaxFileBytes)); err != nil {
		return refuse("decode", 1)
	}
	return nil
}

func validatePNGChunks(data []byte) error {
	if len(data) < 8 || !bytes.Equal(data[:8], []byte{137, 80, 78, 71, 13, 10, 26, 10}) {
		return refuse("decode", 1)
	}
	for offset := 8; offset < len(data); {
		if len(data)-offset < 12 {
			return refuse("decode", 1)
		}
		size := uint64(binary.BigEndian.Uint32(data[offset : offset+4]))
		if size > uint64(len(data)-offset-12) {
			return refuse("decode", 1)
		}
		kind := string(data[offset+4 : offset+8])
		switch kind {
		case "IHDR", "PLTE", "IDAT", "IEND", "tRNS", "gAMA", "cHRM", "sRGB", "sBIT", "pHYs":
		case "tEXt", "zTXt", "iTXt", "eXIf", "iCCP":
			return refuse("metadata", 1)
		default:
			if kind[0]&0x20 != 0 {
				return refuse("metadata", 1)
			}
			return refuse("decode", 1)
		}
		offset += 12 + int(size)
		if kind == "IEND" {
			if size != 0 {
				return refuse("decode", 1)
			}
			if offset != len(data) {
				return refuse("trailing", 1)
			}
			return nil
		}
	}
	return refuse("decode", 1)
}

func validateJPEGEnvelope(data []byte) error {
	if len(data) < 4 || !bytes.Equal(data[:2], []byte{0xff, 0xd8}) {
		return refuse("decode", 1)
	}
	if !bytes.Equal(data[len(data)-2:], []byte{0xff, 0xd9}) {
		return refuse("trailing", 1)
	}
	for offset := 2; offset < len(data)-2; {
		if data[offset] != 0xff {
			return refuse("decode", 1)
		}
		for offset < len(data) && data[offset] == 0xff {
			offset++
		}
		if offset >= len(data) {
			return refuse("decode", 1)
		}
		marker := data[offset]
		offset++
		if marker == 0xda {
			return nil
		}
		if marker == 0xd9 {
			if offset != len(data) {
				return refuse("trailing", 1)
			}
			return nil
		}
		if marker == 0x01 || marker >= 0xd0 && marker <= 0xd7 {
			continue
		}
		if len(data)-offset < 2 {
			return refuse("decode", 1)
		}
		size := int(binary.BigEndian.Uint16(data[offset : offset+2]))
		if size < 2 || size > len(data)-offset {
			return refuse("decode", 1)
		}
		if marker == 0xfe || marker >= 0xe0 && marker <= 0xef && marker != 0xe0 && marker != 0xee {
			return refuse("metadata", 1)
		}
		offset += size
	}
	return refuse("decode", 1)
}
