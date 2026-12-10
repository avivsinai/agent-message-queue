package usage

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"time"
)

var (
	tsKey        = []byte(`"timestamp":"`)
	createdAtKey = []byte(`"created_at":"`)
)

// lineTime dates a transcript line by its first "timestamp" or "created_at"
// string field.
func lineTime(line []byte) (time.Time, bool) {
	for _, key := range [][]byte{tsKey, createdAtKey} {
		i := bytes.Index(line, key)
		if i < 0 {
			continue
		}
		rest := line[i+len(key):]
		j := bytes.IndexByte(rest, '"')
		if j < 0 {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, string(rest[:j])); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// seekWindow returns an offset at or before the first line dated at or after
// since. Transcripts are append-ordered, so a binary search over byte
// offsets finds it; each probe reads to the next newline and dates the first
// dated line after it. Below 1 MiB the search stops and reads from there.
func seekWindow(f *os.File, size int64, since time.Time, b *budget, window *readWindow) int64 {
	lo, hi := int64(0), size
	for hi-lo > 1<<20 {
		mid := lo + (hi-lo)/2
		t, ok := firstTimeAfter(f, mid, b)
		if !ok || !t.Before(since) {
			if ok {
				window.include(t)
			}
			hi = mid
		} else {
			lo = mid
		}
	}
	return lo
}

// firstTimeAfter dates the first dated line that starts after off.
func firstTimeAfter(f *os.File, off int64, b *budget) (time.Time, bool) {
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return time.Time{}, false
	}
	r := b.header(f)
	first := off > 0 // the line under off is partial
	for k := 0; k < 64; k++ {
		line, err := readLine(r, b)
		if !first && line != nil {
			if t, ok := lineTime(line); ok {
				return t, true
			}
		}
		first = false
		if err != nil && !errors.Is(err, errLineTooLong) {
			return time.Time{}, false
		}
	}
	return time.Time{}, false
}

// errLineTooLong marks a line over maxLine; it was consumed, not returned.
var errLineTooLong = errors.New("line over the length limit")

// errBudget marks a read the run's budget stopped; the line under it is
// not finished.
var errBudget = errors.New("usage read budget spent")

// readLine returns the next line without its newline, and io.EOF after the
// last line. Every chunk read is charged to b, and a line still unfinished
// when b is spent stops with errBudget, so one long line cannot outrun the
// budget. A line over maxLine is consumed and returned as nil with
// errLineTooLong.
func readLine(r *bufio.Reader, b *budget) ([]byte, error) {
	// Fast path: the line sits in the reader's buffer, so ReadSlice
	// returned it whole. The slice is valid only until the next read,
	// which is fine: the caller consumes it before reading again. This
	// spares the per-line copy and allocation a transcript scan would
	// otherwise pay on every row.
	chunk, err := r.ReadSlice('\n')
	b.bytes -= int64(len(chunk))
	if err == nil {
		if len(chunk) > maxLine {
			return nil, errLineTooLong
		}
		return bytes.TrimRight(chunk, "\r\n"), nil
	}
	var buf []byte
	var n int64
	tooLong := false
	if len(chunk) > maxLine {
		tooLong, buf = true, nil
	} else {
		buf = append(buf, chunk...)
	}
	n = int64(len(chunk))
	for {
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			if b.spent() {
				return nil, errBudget
			}
		case err != nil && len(chunk) == 0 && n == 0:
			return nil, err
		case tooLong:
			if err == nil {
				err = errLineTooLong
			} else {
				err = errors.Join(errLineTooLong, err)
			}
			return nil, err
		default:
			return bytes.TrimRight(buf, "\r\n"), err
		}
		chunk, err = r.ReadSlice('\n')
		n += int64(len(chunk))
		b.bytes -= int64(len(chunk))
		if !tooLong {
			if len(buf)+len(chunk) > maxLine {
				tooLong, buf = true, nil
			} else {
				buf = append(buf, chunk...)
			}
		}
	}
}

// scan reads from off and reports its last complete line boundary. An
// unterminated last line can contribute to this read, but prevents resuming
// the parser state on growth because the writer may still complete it.
func scan(f *os.File, off int64, keys [][]byte, b *budget, skipped *int, fn func(line []byte) bool) scanEnd {
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return scanEnd{}
	}
	r := b.scanner(f)
	start := b.bytes
	lastLine, completeOffset := int64(0), off
	for {
		if b.spent() {
			return scanEnd{byteLimited: b.bytes <= 0 && b.clock().Before(b.deadline), offset: completeOffset, lastLine: lastLine}
		}
		before := b.bytes
		line, err := readLine(r, b)
		if errors.Is(err, errLineTooLong) {
			*skipped++
		}
		// Only a newline-terminated line can anchor the next pass.
		if line != nil && err == nil {
			lastLine = before - b.bytes
			completeOffset = off + start - b.bytes
		}
		if line != nil && hasAny(line, keys) && !fn(line) {
			return scanEnd{done: true}
		}
		switch {
		case errors.Is(err, io.EOF):
			return scanEnd{done: true, offset: off + start - before, lastLine: lastLine, unterminated: before != b.bytes}
		case errors.Is(err, errBudget):
			return scanEnd{byteLimited: b.bytes <= 0 && b.clock().Before(b.deadline), offset: completeOffset, lastLine: lastLine}
		case err != nil && !errors.Is(err, errLineTooLong):
			return scanEnd{}
		}
	}
}

type scanEnd struct {
	byteLimited  bool
	done         bool
	offset       int64
	lastLine     int64
	unterminated bool
}

func hasAny(line []byte, keys [][]byte) bool {
	for _, k := range keys {
		if bytes.Contains(line, k) {
			return true
		}
	}
	return false
}

// headLines bounds how far into a session file the reader looks for its
// identity fields.
const headLines = 32

// headField returns the first value field finds among the file's first
// lines. found is false when the lines hold none; err is set when they could
// not all be read, so the file's identity is unknown rather than absent.
func headField(f *os.File, b *budget, field func([]byte) (string, bool)) (string, bool, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", false, err
	}
	r := b.header(f)
	for k := 0; k < headLines; k++ {
		line, err := readLine(r, b)
		if line != nil {
			if v, ok := field(line); ok {
				return v, true, nil
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			return "", false, nil
		case err != nil && !errors.Is(err, errLineTooLong):
			return "", false, err
		}
	}
	return "", false, nil
}
