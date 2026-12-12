package usage

import (
	"cmp"
	"crypto/sha256"
	"io"
	"os"
	"slices"
	"strings"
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
	agy    map[string]transcript[agyFileRead]
}

func (r *Reader) Read(cfg Config, now time.Time, roots []string, mapping Mapping) Report {
	if r.claude == nil {
		r.claude = map[string]transcript[claudeFile]{}
		r.codex = map[string]transcript[codexFile]{}
		r.pi = map[string]transcript[piFileRead]{}
		r.agy = map[string]transcript[agyFileRead]{}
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
	case Agy:
		data, found := r.agy[path]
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
	version      fsq.FileVersion
	settled      bool
	cwd          string
	inProject    bool
	cacheable    bool
	byteLimited  bool
	window       readWindow
	start, next  int64
	lastLine     int64
	prefixBytes  int64
	payloadBytes int64
	boundary     [sha256.Size]byte
	facts        F
}

// transcriptLimit bounds retained files across each harness's homes.
// transcriptCacheByteLimit bounds total retained in-project row payloads across
// all harnesses so a busy week cannot pin tens of megabytes in steady watch.
const (
	transcriptLimit          = 4096
	transcriptCacheByteLimit = 8 << 20
	maxInternStrings         = 256
)

type cachedPayload interface {
	cacheBytes() int64
}

// shrinkSlice copies live elements into a right-sized backing array when a
// slice holds meaningful unused capacity. Unlike slices.Clip, it releases the
// oversized backing array for GC.
func shrinkSlice[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}
	if cap(s)-len(s) < 16 || cap(s) <= len(s)+len(s)/8 {
		return s
	}
	out := make([]T, len(s))
	copy(out, s)
	return out
}

// stringInterner deduplicates repeated low-cardinality strings (model, session
// id, provider, account keys) within a single transcript read. It is capped so
// unexpected high-cardinality values never grow unbounded, and is discarded
// once the file read completes.
type stringInterner map[string]string

func (in *stringInterner) intern(s string) string {
	if s == "" {
		return ""
	}
	if *in == nil {
		*in = make(map[string]string, 16)
	}
	if existing, ok := (*in)[s]; ok {
		return existing
	}
	if len(*in) >= maxInternStrings {
		return s
	}
	cloned := strings.Clone(s)
	(*in)[cloned] = cloned
	return cloned
}

type cacheEvictCandidate struct {
	harness string
	path    string
	mtime   int64
	bytes   int64
}

// trimCacheBytes evicts the oldest settled in-project transcript payloads when
// total retained payload bytes exceed limit. Byte-limited checkpoints are never
// evicted so large files converge to EOF instead of replaying their prefix, and
// out-of-project metadata stubs stay within transcriptLimit.
func (r *Reader) trimCacheBytes(limit int64) {
	if r == nil || limit <= 0 {
		return
	}
	var total int64
	var candidates []cacheEvictCandidate
	collect := func(harness string, inProject, byteLimited bool, version fsq.FileVersion, payloadBytes int64, path string) {
		if !inProject || payloadBytes <= 0 {
			return
		}
		total += payloadBytes
		if byteLimited {
			return
		}
		var mtime int64
		if f := version.Fields(); f.MtimeNanos != nil {
			mtime = *f.MtimeNanos
		}
		candidates = append(candidates, cacheEvictCandidate{
			harness: harness,
			path:    path,
			mtime:   mtime,
			bytes:   payloadBytes,
		})
	}
	for path, entry := range r.claude {
		collect(Claude, entry.inProject, entry.byteLimited, entry.version, entry.payloadBytes, path)
	}
	for path, entry := range r.codex {
		collect(Codex, entry.inProject, entry.byteLimited, entry.version, entry.payloadBytes, path)
	}
	for path, entry := range r.pi {
		collect(Pi, entry.inProject, entry.byteLimited, entry.version, entry.payloadBytes, path)
	}
	for path, entry := range r.agy {
		collect(Agy, entry.inProject, entry.byteLimited, entry.version, entry.payloadBytes, path)
	}
	if total <= limit || len(candidates) == 0 {
		return
	}
	slices.SortFunc(candidates, func(a, b cacheEvictCandidate) int {
		if c := cmp.Compare(a.mtime, b.mtime); c != 0 {
			return c
		}
		if c := cmp.Compare(a.harness, b.harness); c != 0 {
			return c
		}
		return cmp.Compare(a.path, b.path)
	})
	for _, c := range candidates {
		if total <= limit {
			break
		}
		switch c.harness {
		case Claude:
			delete(r.claude, c.path)
		case Codex:
			delete(r.codex, c.path)
		case Pi:
			delete(r.pi, c.path)
		case Agy:
			delete(r.agy, c.path)
		}
		total -= c.bytes
	}
}

// loadTranscript passes a previous parser state to read only if the file
// still has the same entry identity, grew, and the old window still applies.
// read verifies the boundary and the seek before using the state.
func loadTranscript[F cachedPayload](cache map[string]transcript[F], path string, since time.Time, eligible Eligible, b *budget, open func() (*os.File, error), read func(*os.File, *transcript[F]) transcript[F]) transcript[F] {
	var v fsq.FileVersion
	var stable, versioned bool
	var resume *transcript[F]
	if cache != nil {
		var err error
		v, stable, err = fsq.LstatVersion(path, b.clock())
		versioned = err == nil
		old, ok := cache[path]
		if ok && err == nil && old.window.covers(since) &&
			(old.cwd == "" || old.inProject == eligible(old.cwd)) {
			if stable && old.settled && v == old.version && !old.byteLimited {
				return old
			}
			if old.next > 0 && (v.GrewFrom(old.version) || old.byteLimited && v == old.version) {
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
	data := read(f, resume)
	if cache == nil {
		return data
	}
	// A byte-limited checkpoint is resumable immediately. Its later
	// settled version can reuse the facts without reopening them.
	if versioned && data.cacheable && (stable || data.next > 0) {
		if after, _, err := fsq.LstatVersion(path, b.clock()); err == nil && after == v {
			if _, ok := cache[path]; ok || len(cache) < transcriptLimit {
				data.version, data.settled = v, stable
				if data.inProject {
					data.payloadBytes = data.facts.cacheBytes()
				} else {
					data.payloadBytes = 0
				}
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
	if t.start != previous.start {
		return t.start
	}
	boundary, ok := lineHash(f, previous.next, previous.lastLine)
	if !ok || boundary != previous.boundary {
		return t.start
	}
	t.facts = previous.facts
	t.next, t.lastLine, t.boundary = previous.next, previous.lastLine, previous.boundary
	if previous.window.bounded {
		t.window.include(previous.window.through)
	}
	return previous.next
}

func (t *transcript[F]) finish(f *os.File, end scanEnd, caching bool) {
	t.cacheable = end.done || end.byteLimited
	t.byteLimited = end.byteLimited
	if (end.done || end.byteLimited) && !end.unterminated && end.lastLine == 0 && end.offset == t.next {
		return
	}
	t.next = 0
	if (end.done || end.byteLimited) && !end.unterminated {
		if boundary, ok := lineHash(f, end.offset, end.lastLine); ok {
			t.next, t.lastLine, t.boundary = end.offset, end.lastLine, boundary
		}
	}
}
