package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// piHeader is a pi session file's first line. A fork records the path of
// the file it was copied from as parentSession.
type piHeader struct {
	Type          string          `json:"type"`
	Version       json.RawMessage `json:"version"`
	ID            string          `json:"id"`
	Cwd           string          `json:"cwd"`
	ParentSession string          `json:"parentSession"`
}

// piLine is an assistant message entry. Only these entries are counted;
// "usage" entries and compaction usage would count the same tokens twice. A
// fork copies its parent's entries, id and timestamp unchanged, into its own
// file, so an entry counts once across the account's files, for the session
// that wrote it.
// cost.total is the provider's billed cost when totalFromProvider is true,
// otherwise a catalog estimate; a total of 0 with no flag reports no cost.
type piLine struct {
	Type      string    `json:"type"`
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Message   struct {
		Role    string          `json:"role"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			In         int64 `json:"input"`
			Out        int64 `json:"output"`
			CacheRead  int64 `json:"cacheRead"`
			CacheWrite int64 `json:"cacheWrite"`
			Cost       *struct {
				Total             float64 `json:"total"`
				TotalFromProvider bool    `json:"totalFromProvider"`
			} `json:"cost"`
		} `json:"usage"`
	} `json:"message"`
}

// piUserKey gates the prompt pass: a pi session's user messages are
// message entries with role user, written beside the assistant entries the
// spend pass reads.
var (
	piUserKey  = []byte(`"role":"user"`)
	piScanKeys = [][]byte{[]byte(`"assistant"`), piUserKey}
)

// notePiPrompt reads one user message entry: the person's or AMQ's typed
// prompt. The entry's text is inspected here and never kept: only the
// class and the time are recorded.
func notePiPrompt(raw []byte, since time.Time, sessionID string, sessions map[string]*Session) {
	var l piLine
	if json.Unmarshal(raw, &l) != nil || l.Type != "message" || l.Message.Role != "user" || l.Timestamp.Before(since) {
		return
	}
	class, ok := piPromptClass(l.Message.Content)
	if !ok {
		return
	}
	s := sessions[sessionID]
	if s == nil {
		s = &Session{Harness: Pi, ID: sessionID}
		sessions[sessionID] = s
	}
	s.prompts = append(s.prompts, prompt{at: l.Timestamp, class: class})
}

// piPromptClass classes a user entry's content: a plain string, or text
// blocks, are a typed row, classed by the wake matcher; anything else
// (images, tool output) is not a turn-starting row.
func piPromptClass(content json.RawMessage) (promptClass, bool) {
	var text string
	image := false
	var str string
	if json.Unmarshal(content, &str) == nil {
		text = str
	} else {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(content, &blocks) != nil {
			return "", false
		}
		for _, b := range blocks {
			if b.Type == "image" {
				image = true
				continue
			}
			if b.Type != "text" {
				return "", false
			}
			text += b.Text
		}
	}
	if text == "" && !image {
		return "", false
	}
	class, ok := harnessClass(text)
	if !ok {
		return "", false
	}
	// An image-only row carries no text to class; a person attached it.
	if class == promptOther && text == "" && image {
		return promptOwner, true
	}
	return class, true
}

const piNoLimits = "limit unknown (pi records no plan limits)"

func readPi(acct *Account, files []file, now time.Time, eligible Eligible, b *budget) {
	since := now.Add(-span)
	sessions := map[string]*Session{}
	entries := &piEntries{files: map[string]*piFile{}, index: map[piEntry]int{}}
	var unknown string
	for i := range files {
		if b.spent() {
			break
		}
		fl := &files[i]
		f, err := openFile(fl)
		if err != nil {
			continue // unread: the totals say "at least"
		}
		switch readPiSession(f, filepath.Clean(fl.path), since, eligible, b, &acct.Skipped, sessions, entries, &unknown) {
		case readDone:
			acct.Read++
		case readUnverified:
			acct.Unverified++
		}
		_ = f.Close()
	}
	for _, c := range entries.list {
		id := entries.owner(c)
		s := sessions[id]
		if s == nil {
			s = &Session{Harness: Pi, ID: id}
			sessions[id] = s
		}
		s.events = append(s.events, c.ev)
	}
	acct.Sessions = sortedSessions(sessions)
	reason := piNoLimits
	if unknown != "" {
		reason = "limit unknown (" + unknown + ")"
	}
	acct.Limits = append(acct.Limits, Limit{Kind: "unknown", Source: "none", Reason: reason})
}

// piEntry identifies an entry across files: ids are short, so the timestamp
// keeps two sessions' entries apart.
type piEntry struct {
	id string
	at int64 // Unix nanoseconds: one instant, whatever its zone
}

// piEntries holds each counted entry once, in read order, with the files
// that hold it. An entry counts for the session that wrote it: the oldest
// file along the fork's parentSession links that holds it. While a link
// leads to a file that was not read to the end, the entry's origin is
// unknown and it belongs to no session (ID ""), never to a fork.
type piEntries struct {
	files map[string]*piFile
	index map[piEntry]int
	list  []*piCount
}

// piFile is one verified session file: its session, the path of the file
// it was forked from, and whether it was read to the end.
type piFile struct {
	id, parent string
	complete   bool
}

type piCount struct {
	ev event
	// first is the first file read that holds the entry; in holds them all.
	first string
	in    map[string]bool
}

func (e *piEntries) add(path, id string, ev event) {
	if id == "" {
		e.list = append(e.list, &piCount{ev: ev, first: path})
		return
	}
	k := piEntry{id, ev.at.UnixNano()}
	if i, ok := e.index[k]; ok {
		e.list[i].in[path] = true
		return
	}
	e.index[k] = len(e.list)
	e.list = append(e.list, &piCount{ev: ev, first: path, in: map[string]bool{path: true}})
}

// owner is the session that wrote the entry, or "" while that is unknown.
// An entry without an id cannot be followed, so it stays with its file.
func (e *piEntries) owner(c *piCount) string {
	path := c.first
	for hops := 0; hops < 64; hops++ {
		f := e.files[path]
		if c.in == nil || f.parent == "" {
			return f.id
		}
		if c.in[f.parent] {
			path = f.parent
			continue
		}
		if p := e.files[f.parent]; p != nil && p.complete {
			return f.id // the parent was read whole without it
		}
		return ""
	}
	return ""
}

func readPiSession(f *os.File, path string, since time.Time, eligible Eligible, b *budget, skipped *int, sessions map[string]*Session, entries *piEntries, unknown *string) readOutcome {
	r := bufio.NewReaderSize(f, 1<<16)
	line, _ := readLine(r, b)
	var h piHeader
	if line == nil || json.Unmarshal(line, &h) != nil || h.Type != "session" || h.ID == "" || h.Cwd == "" {
		return readIncomplete
	}
	if !eligible(h.Cwd) {
		return readDone
	}
	if string(h.Version) != strconv.Itoa(piFormat) {
		s := sessions[h.ID]
		if s == nil {
			s = &Session{Harness: Pi, ID: h.ID}
			sessions[h.ID] = s
		}
		// Never echo the file's own version bytes into any output; an
		// unsupported or non-integer version reports one fixed diagnostic.
		s.Unknown = "pi session version is not verified"
		if *unknown == "" {
			*unknown = s.Unknown
		}
		return readUnverified
	}
	info, err := f.Stat()
	if err != nil {
		return readIncomplete
	}
	file := &piFile{id: h.ID}
	if h.ParentSession != "" {
		file.parent = filepath.Clean(h.ParentSession)
	}
	entries.files[path] = file
	done := scan(f, seekWindow(f, info.Size(), since, b), piScanKeys, b, skipped, func(raw []byte) bool {
		if bytes.Contains(raw, piUserKey) {
			notePiPrompt(raw, since, h.ID, sessions)
			return true
		}
		var l piLine
		if json.Unmarshal(raw, &l) != nil || l.Type != "message" || l.Message.Role != "assistant" || l.Message.Usage == nil || l.Timestamp.Before(since) {
			return true
		}
		u := l.Message.Usage
		c := Counts{In: u.In, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, Out: u.Out}
		if u.Cost != nil && (u.Cost.Total != 0 || u.Cost.TotalFromProvider) {
			total := u.Cost.Total
			c.Cost, c.CostKind = &total, "catalog estimate"
			if u.Cost.TotalFromProvider {
				c.CostKind = "provider-billed"
			}
		}
		entries.add(path, l.ID, event{at: l.Timestamp, model: l.Message.Model, Counts: c})
		return true
	})
	file.complete = done
	if done {
		return readDone
	}
	return readIncomplete
}
