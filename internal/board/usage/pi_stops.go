package usage

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// piTurnKeys select every line that can change how the last turn ended.
var piTurnKeys = [][]byte{[]byte(`"assistant"`), piUserKey}

// PiStops keeps, for each recorded Pi session file, how far it was read and
// how its last turn ended, so a pass reads only what a session added. Calls
// on one PiStops are serial.
type PiStops struct {
	tails map[string]piTail
}

type piTail struct {
	version fsq.FileVersion
	settled bool
	id, cwd string
	turn    piTurnEnd
	// next is the end of the last complete line read. Harness transcripts are
	// append-only: a later pass goes on from there while the file grew in
	// place and that line's hash still matches.
	next, lastLine int64
	boundary       [sha256.Size]byte
}

// Read returns the current stop of each path that ends in one. A path that
// fails the recorded-path checks, belongs to another project, or cannot be
// read to its end has no stop.
func (p *PiStops) Read(paths, roots []string) map[string]PiModelStop {
	return p.read(paths, roots, time.Now)
}

func (p *PiStops) read(paths, roots []string, clock func() time.Time) map[string]PiModelStop {
	eligible := projectEligible(roots)
	since := clock().Add(-span)
	b := &budget{deadline: clock().Add(DefaultBudgetWall), bytes: DefaultBudgetBytes, clock: clock}
	tails := make(map[string]piTail, len(paths))
	stops := make(map[string]PiModelStop)
	for _, path := range paths {
		info, reason := recordedPath(path)
		if reason != "" || info.ModTime().Before(since) {
			continue
		}
		tail, read := p.tails[path].advance(path, since, eligible, b)
		if tail.id == "" {
			continue
		}
		tails[path] = tail
		if stop, ok := tail.turn.stop(tail.id); read && ok {
			stops[path] = stop
		}
	}
	p.tails = tails
	return stops
}

// advance reads what path gained since t. read is false when the end of the
// file was not reached: an older stop is then no longer known to hold.
func (t piTail) advance(path string, since time.Time, eligible Eligible, b *budget) (next piTail, read bool) {
	version, stable, err := fsq.LstatVersion(path, b.clock())
	if err == nil && stable && t.settled && version == t.version && eligible(t.cwd) {
		return t, true
	}
	f, _, reason := openRecordedSessionFile(path)
	if reason != "" {
		return piTail{}, false
	}
	defer func() { _ = f.Close() }()
	opened, settled, openErr := fsq.OpenVersion(f, b.clock())
	versioned := err == nil && openErr == nil && opened != (fsq.FileVersion{}) && opened == version

	header, ok := readPiHeader(f, b)
	if !ok || string(header.Version) != strconv.Itoa(piFormat) || !eligible(header.Cwd) {
		return piTail{}, false
	}
	next = piTail{id: header.ID, cwd: header.Cwd}
	offset := int64(0)
	if versioned && t.next > 0 && t.id == header.ID && t.cwd == header.Cwd && (version == t.version || version.GrewFrom(t.version)) {
		if boundary, ok := lineHash(f, t.next, t.lastLine); ok && boundary == t.boundary {
			next.turn, next.next, next.lastLine, next.boundary = t.turn, t.next, t.lastLine, t.boundary
			offset = t.next
		}
	}
	if offset == 0 {
		info, err := f.Stat()
		if err != nil {
			return piTail{}, false
		}
		offset = seekWindow(f, info.Size(), since, b)
	}
	end := scan(f, offset, piTurnKeys, b, &next.turn.skipped, func(raw []byte) bool {
		next.turn.observe(raw)
		return true
	})
	switch {
	case end.unterminated || !end.done && !b.spent():
		// The writer can still complete this line, or the read failed: the
		// next pass starts over.
		next.next = 0
	case end.lastLine > 0:
		next.next = 0
		if boundary, ok := lineHash(f, end.offset, end.lastLine); ok {
			next.next, next.lastLine, next.boundary = end.offset, end.lastLine, boundary
		}
	}
	if !versioned {
		next.next = 0
		return next, end.done
	}
	next.version, next.settled = version, stable && settled && end.done
	return next, end.done
}

// readPiHeader reads the session line that starts every pi session file.
func readPiHeader(f *os.File, b *budget) (piHeader, bool) {
	var h piHeader
	line, _ := readLine(b.header(f), b)
	if line == nil || json.Unmarshal(line, &h) != nil || h.Type != "session" || h.ID == "" || h.Cwd == "" {
		return piHeader{}, false
	}
	return h, true
}

// lineHash hashes the length bytes that end at end.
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
