package edge

import (
	"hash"
	"io"
)

// TrimmedJSONHashWriter hashes JSON bytes with leading and trailing JSON
// whitespace removed, without buffering the complete document. Callers must
// write the whole document before reading the digest. The writer itself never
// discards input bytes; Write reports the original length.
type TrimmedJSONHashWriter struct {
	h       hash.Hash
	started bool
	pending []byte
	// Total is the number of source bytes consumed, including whitespace.
	Total int64
}

func NewTrimmedJSONHashWriter(h hash.Hash) *TrimmedJSONHashWriter {
	return &TrimmedJSONHashWriter{h: h}
}

// Started reports whether the source contains a non-whitespace byte.
func (w *TrimmedJSONHashWriter) Started() bool {
	return w.started
}

// Sum appends the digest of all non-trimmed bytes to b.
func (w *TrimmedJSONHashWriter) Sum(b []byte) []byte {
	return w.h.Sum(b)
}

func isTrimmedJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func (w *TrimmedJSONHashWriter) Write(p []byte) (int, error) {
	n := len(p)
	w.Total += int64(n)
	if !w.started {
		i := 0
		for i < len(p) && isTrimmedJSONSpace(p[i]) {
			i++
		}
		p = p[i:]
		if len(p) == 0 {
			return n, nil
		}
		w.started = true
	}
	end := len(p)
	for end > 0 && isTrimmedJSONSpace(p[end-1]) {
		end--
	}
	if end == 0 {
		w.pending = append(w.pending, p...)
		return n, nil
	}
	if len(w.pending) > 0 {
		_, _ = w.h.Write(w.pending)
		w.pending = w.pending[:0]
	}
	_, _ = w.h.Write(p[:end])
	if end < len(p) {
		w.pending = append(w.pending, p[end:]...)
	}
	return n, nil
}

var _ io.Writer = (*TrimmedJSONHashWriter)(nil)
