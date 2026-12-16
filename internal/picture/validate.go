package picture

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"image"
	"image/color"
	"io"
)

func decodedPictureBytes(config image.Config) int64 {
	bytesPerPixel := 8
	switch config.ColorModel {
	case color.GrayModel, color.AlphaModel:
		bytesPerPixel = 1
	case color.Gray16Model, color.Alpha16Model:
		bytesPerPixel = 2
	case color.RGBAModel, color.NRGBAModel, color.CMYKModel, color.YCbCrModel:
		bytesPerPixel = 4
	case color.RGBA64Model, color.NRGBA64Model:
		bytesPerPixel = 8
	default:
		if _, ok := config.ColorModel.(color.Palette); ok {
			bytesPerPixel = 1
		}
	}
	return int64(config.Width) * int64(config.Height) * int64(bytesPerPixel)
}

func validateFullImage(mime string, data []byte, decodedBytes int64) error {
	switch mime {
	case "image/png":
		if err := validatePNGChunks(data, decodedBytes); err != nil {
			return err
		}
	case "image/jpeg":
		if err := validateJPEGEnvelope(data); err != nil {
			return err
		}
	}
	// Configuration and both size caps have already passed. Keep the reader
	// bounded as a second guard against expansion beyond the source limit.
	if _, _, err := image.Decode(io.LimitReader(bytes.NewReader(data), MaxFileBytes)); err != nil {
		return refuse("decode", 1)
	}
	return nil
}

func validatePNGChunks(data []byte, decodedBytes int64) error {
	if len(data) < 8 || !bytes.Equal(data[:8], []byte{137, 80, 78, 71, 13, 10, 26, 10}) {
		return refuse("decode", 1)
	}
	var idat bytes.Buffer
	for offset := 8; offset < len(data); {
		if len(data)-offset < 12 {
			return refuse("decode", 1)
		}
		size := uint64(binary.BigEndian.Uint32(data[offset : offset+4]))
		if size > uint64(len(data)-offset-12) {
			return refuse("decode", 1)
		}
		kind := string(data[offset+4 : offset+8])
		payload := data[offset+8 : offset+8+int(size)]
		switch kind {
		case "gAMA":
			if len(payload) != 4 {
				return refuse("metadata", 1)
			}
		case "cHRM":
			if len(payload) != 32 {
				return refuse("metadata", 1)
			}
		case "sRGB":
			if len(payload) != 1 {
				return refuse("metadata", 1)
			}
		case "pHYs":
			if len(payload) != 9 {
				return refuse("metadata", 1)
			}
		case "sBIT":
			if len(payload) < 1 || len(payload) > 4 {
				return refuse("metadata", 1)
			}
		}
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
		if kind == "IDAT" {
			_, _ = idat.Write(payload)
		}
		offset += 12 + int(size)
		if kind == "IEND" {
			if size != 0 {
				return refuse("decode", 1)
			}
			if offset != len(data) {
				return refuse("trailing", 1)
			}
			return validatePNGZlib(idat.Bytes(), decodedBytes)
		}
	}
	return refuse("decode", 1)
}

func validatePNGZlib(data []byte, decodedBytes int64) error {
	reader := bytes.NewReader(data)
	inflater, err := zlib.NewReader(reader)
	if err != nil {
		return refuse("decode", 1)
	}
	// Rows carry one filter byte per row. MaxPixels bounds that overhead too.
	limit := decodedBytes + MaxPixels
	written, readErr := io.Copy(io.Discard, io.LimitReader(inflater, limit+1))
	closeErr := inflater.Close()
	if readErr != nil || closeErr != nil || written > limit {
		return refuse("decode", 1)
	}
	if reader.Len() != 0 {
		return refuse("trailing", 1)
	}
	return nil
}

func validateJPEGEnvelope(data []byte) error {
	if len(data) < 4 || !bytes.Equal(data[:2], []byte{0xff, 0xd8}) {
		return refuse("decode", 1)
	}
	sofSeen := false
	for offset := 2; offset < len(data); {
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
		if marker == 0xd9 {
			if offset != len(data) {
				return refuse("trailing", 1)
			}
			return nil
		}
		if marker == 0xd8 || marker >= 0xd0 && marker <= 0xd7 {
			continue
		}
		if marker < 0xc0 {
			return refuse("decode", 1)
		}
		if len(data)-offset < 2 {
			return refuse("decode", 1)
		}
		size := int(binary.BigEndian.Uint16(data[offset : offset+2]))
		if size < 2 || size > len(data)-offset {
			return refuse("decode", 1)
		}
		payload := data[offset+2 : offset+size]
		if marker >= 0xc0 && marker <= 0xc3 || marker >= 0xc5 && marker <= 0xc7 || marker >= 0xc9 && marker <= 0xcb || marker >= 0xcd && marker <= 0xcf {
			sofSeen = true
		}
		offset += size
		if marker == 0xe0 && !sofSeen && len(payload) == 14 && string(payload[:5]) == "JFIF\x00" && payload[12] == 0 && payload[13] == 0 {
			continue
		}
		if marker == 0xee && !sofSeen && len(payload) == 12 && string(payload[:5]) == "Adobe" {
			continue
		}
		if marker == 0xda {
			for offset < len(data) {
				if data[offset] != 0xff {
					offset++
					continue
				}
				if offset+1 >= len(data) {
					return refuse("decode", 1)
				}
				next := data[offset+1]
				switch {
				case next == 0x00 || next >= 0xd0 && next <= 0xd7:
					offset += 2
				case next == 0xff:
					offset++
				default:
					goto scanDone
				}
			}
		scanDone:
			continue
		}
		if marker == 0xfe || marker >= 0xe0 && marker <= 0xef {
			return refuse("metadata", 1)
		}
	}
	return refuse("decode", 1)
}
