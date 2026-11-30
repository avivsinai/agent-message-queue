package usage

import (
	"crypto/sha256"
	"io"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Reader keeps transient per-file parser state for one watch. Its owner calls
// Read serially. The report and all cross-file reductions are rebuilt on
// every pass using the current project roots, file order, prices and mapping.
type Reader struct {
	claude map[string]transcript[claudeFile]
	codex  map[string]transcript[codexFile]
	pi     map[string]transcript[piFileRead]
}

func (r *Reader) Read(cfg Config, now time.Time, roots []string, mapping Mapping) Report {
	if r.claude == nil {
		r.claude = map[string]transcript[claudeFile]{}
		r.codex = map[string]transcript[codexFile]{}
		r.pi = map[string]transcript[piFileRead]{}
	}
	return readWithCheckpoints(cfg, now, roots, mapping, time.Now, r)
}

// hasVersion allows a recorded path to use a prior opening when its path
// checks still pass. It does not authorize reading a recorded path.
func (r *Reader) hasVersion(harness, path string, clock time.Time) bool {
	var v fsq.FileVersion
	var ok bool
	switch harness {
	case Claude:
		data, found := r.claude[path]
		v, ok = data.version, found && data.settled
	case Codex:
		data, found := r.codex[path]
		v, ok = data.version, found && data.settled
	case Pi:
		data, found := r.pi[path]
		v, ok = data.version, found && data.settled
	}
	if !ok {
		return false
	}
	current, stable, err := fsq.LstatVersion(path, clock)
	return err == nil && stable && current == v
}

func dropMissing[F any](cache map[string]transcript[F], listed map[string]bool) {
	for path := range cache {
		if !listed[path] {
			delete(cache, path)
		}
	}
}

// readWindow remembers when a seek decision or a parsed row can first change
// as the input window moves. A clock reversal also requires a fresh read.
type readWindow struct {
	since, through time.Time
	bounded        bool
}

func (w *readWindow) include(at time.Time) {
	if !w.bounded || at.Before(w.through) {
		w.through, w.bounded = at, true
	}
}

func (w readWindow) covers(since time.Time) bool {
	return !since.Before(w.since) && (!w.bounded || !since.After(w.through))
}

// Harness transcripts are append-only. A checkpoint can resume after its
// last complete line while the file and header identities and that whole
// line's hash still match.
type transcript[F any] struct {
	version     fsq.FileVersion
	settled     bool
	cwd         string
	inProject   bool
	cacheable   bool
	byteLimited bool
	window      readWindow
	start, next int64
	lastLine    int64
	prefixBytes int64
	charged     int64
	minBytes    int64
	boundary    [sha256.Size]byte
	facts       F
}

// transcriptLimit bounds retained files across each harness's homes.
const transcriptLimit = 4096

// loadTranscript passes a previous parser state to read only if the file
// still has the same entry identity, grew, and the old window still applies.
// read verifies the boundary and the seek before using the state.
func loadTranscript[F any](cache map[string]transcript[F], path string, since time.Time, eligible Eligible, b *budget, open func() (*os.File, error), read func(*os.File, *transcript[F]) transcript[F]) transcript[F] {
	var v fsq.FileVersion
	var stable, versioned bool
	var resume *transcript[F]
	if cache != nil {
		var err error
		v, stable, err = fsq.LstatVersion(path, b.clock())
		versioned = err == nil
		old, ok := cache[path]
		if ok && err == nil && old.fits(b.bytes) && old.window.covers(since) &&
			(old.cwd == "" || old.inProject == eligible(old.cwd)) {
			if stable && old.settled && v == old.version {
				b.bytes -= old.charged
				return old
			}
			if old.next > 0 && v.GrewFrom(old.version) {
				resume = &old
			}
		}
	}
	f, err := open()
	if err != nil {
		delete(cache, path)
		return transcript[F]{}
	}
	defer func() { _ = f.Close() }()
	if versioned {
		opened, settled, err := fsq.OpenVersion(f, b.clock())
		if err != nil || opened == (fsq.FileVersion{}) || opened != v {
			resume = nil
			versioned = false
		} else {
			stable = stable && settled
		}
	}
	left := b.bytes
	b.lastAvailable = left
	data := read(f, resume)
	if cache == nil {
		return data
	}
	data.charged = left - b.bytes
	data.minBytes = left - b.lastAvailable + 1
	// A recent file version can only support an append checkpoint. To
	// skip an open later, the version must have been settled when read.
	if versioned && data.cacheable && (stable || data.next > 0) {
		if after, _, err := fsq.LstatVersion(path, b.clock()); err == nil && after == v {
			if _, ok := cache[path]; ok || len(cache) < transcriptLimit {
				data.version, data.settled = v, stable
				cache[path] = data
			}
			return data
		}
	}
	if resume == nil {
		delete(cache, path)
	}
	return data
}

// A byte-limited read is reusable while the allowance would pass every
// earlier budget check and stop at the same check as the last read.
func (t transcript[F]) fits(bytes int64) bool {
	if t.byteLimited {
		return t.minBytes <= bytes && bytes <= t.charged
	}
	return bytes > t.charged
}

func lineHash(f *os.File, end, length int64) ([sha256.Size]byte, bool) {
	var digest [sha256.Size]byte
	if length <= 0 || length > maxLine || length > end {
		return digest, false
	}
	h := sha256.New()
	n, err := io.Copy(h, io.NewSectionReader(f, end-length, length))
	if err != nil || n != length {
		return digest, false
	}
	h.Sum(digest[:0])
	return digest, true
}

// resumeFrom reuses the prior parser contribution after the caller checks
// that the current header identifies the same session.
func (t *transcript[F]) resumeFrom(f *os.File, previous *transcript[F], b *budget) int64 {
	if t.start != previous.start || b.bytes <= previous.prefixBytes {
		return t.start
	}
	boundary, ok := lineHash(f, previous.next, previous.lastLine)
	if !ok || boundary != previous.boundary {
		return t.start
	}
	t.facts = previous.facts
	if previous.window.bounded {
		t.window.include(previous.window.through)
	}
	b.bytes -= previous.prefixBytes
	return previous.next
}

func (t *transcript[F]) finish(f *os.File, end scanEnd, caching bool) {
	t.cacheable = end.done || end.byteLimited
	t.byteLimited = end.byteLimited
	t.next = 0
	if caching && end.done && !end.unterminated {
		if boundary, ok := lineHash(f, end.offset, end.lastLine); ok {
			t.next, t.lastLine, t.boundary = end.offset, end.lastLine, boundary
		}
	}
}
