package main

import (
	"fmt"
	"slices"
	"strings"
)

// Error correction codewords per block and number of blocks of QR versions 1
// to 11 at level L. A terminal link does not get dirty, so the level with the
// smallest code is enough, and version 11 holds the longest address.
var (
	qrBlockCheck = []int{7, 10, 15, 20, 26, 18, 20, 24, 30, 18, 20}
	qrBlocks     = []int{1, 1, 1, 1, 1, 2, 2, 2, 2, 4, 4}
)

// qrGrid is a QR code (ISO/IEC 18004) in [y][x] order; true is a dark module.
type qrGrid struct {
	dark, fixed [][]bool
}

func (g *qrGrid) set(x, y int, dark bool) { g.dark[y][x], g.fixed[y][x] = dark, true }

// qrCode encodes text in byte mode.
func qrCode(text string) ([][]bool, error) {
	version, capacity := 0, 0
	for index := range qrBlocks {
		capacity = qrCodewords(index+1) - qrBlocks[index]*qrBlockCheck[index]
		if len(text)+2+(index+1)/10 <= capacity {
			version = index + 1
			break
		}
	}
	if version == 0 {
		return nil, fmt.Errorf("%d bytes do not fit in the QR code", len(text))
	}
	grid := qrFrame(version)
	size := len(grid.dark)
	stream := qrInterleave(qrData(text, version, capacity), version)
	// Two-module columns from the right, up and down in turn. Column 6 is the
	// timing pattern.
	bit := 0
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for step := range size {
			y := step
			if (right+1)&2 == 0 {
				y = size - 1 - step
			}
			for x := right; x > right-2; x-- {
				if grid.fixed[y][x] {
					continue
				}
				dark := bit < len(stream)*8 && stream[bit/8]>>(7-bit%8)&1 == 1
				bit++
				// Mask 0. A reader takes the mask number from the format bits.
				grid.dark[y][x] = dark != ((x+y)%2 == 0)
			}
		}
	}
	return grid.dark, nil
}

// qrCodewords is the number of data and check bytes of a version.
func qrCodewords(version int) int {
	bits := (16*version+128)*version + 64
	if version >= 2 {
		marks := version/7 + 2
		bits -= (25*marks-10)*marks - 55
		if version >= 7 {
			bits -= 36
		}
	}
	return bits / 8
}

// qrData is the mode, the length, the text and the padding.
func qrData(text string, version, capacity int) []byte {
	var bits []bool
	add := func(value, count int) {
		for shift := count - 1; shift >= 0; shift-- {
			bits = append(bits, value>>shift&1 == 1)
		}
	}
	add(4, 4)
	if version < 10 {
		add(len(text), 8)
	} else {
		add(len(text), 16)
	}
	for _, char := range []byte(text) {
		add(int(char), 8)
	}
	add(0, 4)
	data := make([]byte, len(bits)/8, capacity)
	for index, bit := range bits {
		if bit {
			data[index/8] |= 1 << (7 - index%8)
		}
	}
	for pad := byte(0xEC); len(data) < capacity; pad ^= 0xEC ^ 0x11 {
		data = append(data, pad)
	}
	return data
}

// qrInterleave splits the data into blocks, adds the check bytes of each and
// takes one byte of every block in turn.
func qrInterleave(data []byte, version int) []byte {
	total, blocks, check := qrCodewords(version), qrBlocks[version-1], qrBlockCheck[version-1]
	short := blocks - total%blocks
	parts, checks := make([][]byte, blocks), make([][]byte, blocks)
	for index := range blocks {
		length := total/blocks - check
		if index >= short {
			length++
		}
		parts[index], data = data[:length], data[length:]
		checks[index] = qrCheckBytes(parts[index], check)
	}
	var out []byte
	for index := range len(parts[blocks-1]) {
		for _, part := range parts {
			if index < len(part) {
				out = append(out, part[index])
			}
		}
	}
	for index := range check {
		for _, part := range checks {
			out = append(out, part[index])
		}
	}
	return out
}

// qrCheckBytes is the Reed-Solomon remainder of data.
func qrCheckBytes(data []byte, count int) []byte {
	divisor := make([]byte, count)
	divisor[count-1] = 1
	for root, step := byte(1), 0; step < count; root, step = qrMultiply(root, 2), step+1 {
		for index := range divisor {
			divisor[index] = qrMultiply(divisor[index], root)
			if index+1 < count {
				divisor[index] ^= divisor[index+1]
			}
		}
	}
	rest := make([]byte, count)
	for _, value := range data {
		factor := value ^ rest[0]
		rest = append(slices.Delete(rest, 0, 1), 0)
		for index := range rest {
			rest[index] ^= qrMultiply(divisor[index], factor)
		}
	}
	return rest
}

// qrMultiply multiplies in GF(2^8) with the polynomial 0x11D.
func qrMultiply(a, b byte) byte {
	product := 0
	for shift := 7; shift >= 0; shift-- {
		product = product<<1 ^ product>>7*0x11D
		product ^= int(b) >> shift & 1 * int(a)
	}
	return byte(product)
}

// qrFrame draws every module that does not carry data.
func qrFrame(version int) *qrGrid {
	size := version*4 + 17
	grid := &qrGrid{dark: make([][]bool, size), fixed: make([][]bool, size)}
	for y := range size {
		grid.dark[y], grid.fixed[y] = make([]bool, size), make([]bool, size)
	}
	for index := range size {
		grid.set(6, index, index%2 == 0)
		grid.set(index, 6, index%2 == 0)
	}
	// ring draws a square pattern; light names the distances of light rings.
	ring := func(centerX, centerY, radius int, light ...int) {
		for y := max(0, centerY-radius); y <= min(size-1, centerY+radius); y++ {
			for x := max(0, centerX-radius); x <= min(size-1, centerX+radius); x++ {
				distance := max(x-centerX, centerX-x, y-centerY, centerY-y)
				grid.set(x, y, !slices.Contains(light, distance))
			}
		}
	}
	ring(3, 3, 4, 2, 4)
	ring(size-4, 3, 4, 2, 4)
	ring(3, size-4, 4, 2, 4)
	if version >= 2 {
		marks := version/7 + 2
		step := (version*8 + marks*3 + 5) / (marks*4 - 4) * 2
		at := []int{6}
		for index := range marks - 1 {
			at = append(at, size-7-index*step)
		}
		for _, y := range at {
			for _, x := range at {
				corner := x == 6 && y == 6 || x == 6 && y == size-7 || x == size-7 && y == 6
				if !corner {
					ring(x, y, 2, 1)
				}
			}
		}
	}
	// Format: level L and mask 0, with their check bits.
	format := 1 << 3
	rest := format
	for range 10 {
		rest = rest<<1 ^ rest>>9*0x537
	}
	format = (format<<10 | rest) ^ 0x5412
	for index := range 15 {
		dark := format>>index&1 == 1
		switch {
		case index < 6:
			grid.set(8, index, dark)
		case index < 8:
			grid.set(8, index+1, dark)
		case index == 8:
			grid.set(7, 8, dark)
		default:
			grid.set(14-index, 8, dark)
		}
		if index < 8 {
			grid.set(size-1-index, 8, dark)
		} else {
			grid.set(8, size-15+index, dark)
		}
	}
	grid.set(8, size-8, true)
	if version >= 7 {
		rest := version
		for range 12 {
			rest = rest<<1 ^ rest>>11*0x1F25
		}
		bits := version<<12 | rest
		for index := range 18 {
			dark := bits>>index&1 == 1
			grid.set(size-11+index%3, index/3, dark)
			grid.set(index/3, size-11+index%3, dark)
		}
	}
	return grid
}

// qrText draws text as a QR code with two modules in each character cell. It
// sets both colors, so a dark and a light terminal show the same code.
func qrText(text string) (string, error) {
	code, err := qrCode(text)
	if err != nil {
		return "", err
	}
	const quiet = 4
	dark := func(x, y int) bool {
		x, y = x-quiet, y-quiet
		return x >= 0 && y >= 0 && x < len(code) && y < len(code) && code[y][x]
	}
	var out strings.Builder
	for y := 0; y < len(code)+2*quiet; y += 2 {
		out.WriteString("\x1b[38;5;16;48;5;231m")
		for x := range len(code) + 2*quiet {
			switch upper, lower := dark(x, y), dark(x, y+1); {
			case upper && lower:
				out.WriteRune('█')
			case upper:
				out.WriteRune('▀')
			case lower:
				out.WriteRune('▄')
			default:
				out.WriteByte(' ')
			}
		}
		out.WriteString("\x1b[0m\n")
	}
	return out.String(), nil
}
