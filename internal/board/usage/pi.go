package usage

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

func piProvider(provider string) string {
	if provider == "" {
		return "pi"
	}
	return strings.ToLower(provider)
}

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
		Role     string          `json:"role"`
		Model    string          `json:"model"`
		Provider string          `json:"provider"`
		Content  json.RawMessage `json:"content"`
		Usage    *struct {
			In           int64  `json:"input"`
			Out          int64  `json:"output"`
			CacheRead    int64  `json:"cacheRead"`
			CacheWrite   int64  `json:"cacheWrite"`
			CacheWrite1h *int64 `json:"cacheWrite1h"`
			Cost         *struct {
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
	piScanKeys = [][]byte{[]byte(`"assistant"`), piUserKey, []byte(`"model_change"`)}
)

// parsePiPrompt retains the class and time of a typed row.
func parsePiPrompt(raw []byte, since time.Time) (prompt, bool) {
	var l piLine
	if json.Unmarshal(raw, &l) != nil || l.Type != "message" || l.Message.Role != "user" || l.Timestamp.Before(since) {
		return prompt{}, false
	}
	class, ok := piPromptClass(l.Message.Content)
	return prompt{at: l.Timestamp, class: class}, ok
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

// PiModelStop identifies the session whose last turn ended in a model error
// or an affirmative completion.
type PiModelStop struct {
	Model     string    `json:"model,omitempty"`
	SessionID string    `json:"session_id"`
	Detail    string    `json:"detail"`
	At        time.Time `json:"at,omitzero"`
	// Retry is true only for a connection or upstream-service failure.
	// Class and Retry retain the full provider classifier's verdict.
	// Detail is only the bounded display text.
	Class string `json:"class,omitempty"`
	Retry bool   `json:"retry,omitempty"`
	// Completed records an affirmative final assistant completion in a
	// verified file, not the disappearance of an old final error.
	Completed bool `json:"completed,omitempty"`
	// InFlight is true when a new turn follows a connection failure and no
	// answer has arrived. The failure is neither resolved nor the state of
	// the seat.
	InFlight bool `json:"in_flight,omitempty"`
}

// ModelRetryClass contains everything the classifier examined. Queue state
// never stores provider text: this fact stays inside the transcript read.
type ModelRetryClass struct {
	Error  string
	Class  string
	Reason string
}

var (
	modelHTTPStatus       = regexp.MustCompile(`(?im)(?:^\s*(?:error(?::|\s+))?(?:HTTP\s+)?([1-5][0-9]{2})(?:\s|[^\p{L}\p{N}]|$)|\bHTTP\s+([1-5][0-9]{2})(?:\s|[^\p{L}\p{N}]|$))`)
	modelConnectionError  = regexp.MustCompile(`(?i)\b(?:connection|connect|socket)\b[^\n]*\b(?:refused|reset|closed|failed|unreachable|aborted|error|broken)\b|\b(?:no connection|could not be reached|timeout|timed out|dns|tls|eof|circuit breaker|service unavailable|bad gateway|gateway timeout)\b`)
	modelNoAutomaticRetry = regexp.MustCompile(`(?i)\b(?:authentication|unauthorized|forbidden|invalid credentials?|api key|quota|credit balance|billing|rate limit|content filter|content_filter|safety)\b`)
)

// classifyPiModelError examines full provider input before display truncation.
// The second input carries endpoint text retained outside error.message.
func classifyPiModelError(detail, transport string) ModelRetryClass {
	combined := detail
	if transport != "" {
		combined += "\n" + transport
	}
	facts := ModelRetryClass{Error: combined}
	if combined == "" {
		facts.Class = "undetermined"
		return facts
	}
	// Status syntax is recognized before textual negative matches. In
	// particular, "req-429-abc" is not a status restricting an HTTP 503.
	matches := modelHTTPStatus.FindAllStringSubmatch(combined, -1)
	code := 0
	for _, match := range matches {
		value := match[1]
		if value == "" {
			value = match[2]
		}
		code, _ = strconv.Atoi(value)
	}
	switch {
	case (code >= 100 && code < 500 && code != 408) || code >= 600:
		facts.Class, facts.Reason = "client_or_terminal", "provider status requires a changed request or account attention"
	case modelNoAutomaticRetry.MatchString(combined):
		facts.Class, facts.Reason = "authentication_or_limit", "authentication, permission or quota requires account attention"
	case regexp.MustCompile(`(?i)prompt too long|context length|context window|maximum.*tokens`).MatchString(combined):
		facts.Class, facts.Reason = "content", "content length requires a changed request"
	default:
		switch {
		case (code >= 100 && code < 500 && code != 408) || code >= 600:
			facts.Class, facts.Reason = "client_or_terminal", "provider status is not an upstream connection failure"
		case code != 0 || modelConnectionError.MatchString(combined):
			facts.Class, facts.Reason = "connection", "connection or upstream service may recover"
		default:
			facts.Class, facts.Reason = "undetermined", "provider failure needs operator diagnosis"
		}
	}
	return facts
}

func retryableModelConnectionError(detail string) bool {
	return classifyPiModelError(detail, "").Class == "connection"
}

func modelErrorDetail(message string) string {
	var detail strings.Builder
	n := 0
	for _, r := range message {
		if n == 120 || strings.ContainsRune("\r\n\u0085\u2028\u2029", r) {
			break
		}
		if format.IsControl(r) || format.IsBidiControl(r) {
			r = '?'
		}
		detail.WriteRune(r)
		n++
	}
	if line := strings.TrimSpace(detail.String()); line != "" {
		return line
	}
	return "provider supplied no detail"
}

const piNoLimits = "limit unknown (pi records no plan limits)"

func readPi(acct *Account, files []file, now time.Time, eligible Eligible, b *budget, cache map[string]transcript[piFileRead], stops map[string]PiModelStop) {
	since := now.Add(-span)
	sessions := map[string]*Session{}
	entries := &piEntries{files: map[string]*piFile{}, index: map[piEntry]int{}, attrs: sessionAttributions{}}
	var unknown string
	for i := range files {
		if b.spent() {
			break
		}
		fl := &files[i]
		data := loadTranscript(cache, fl.path, since, eligible, b, fl.open, func(f *os.File, previous *transcript[piFileRead]) transcript[piFileRead] {
			return readPiSession(f, since, eligible, b, previous, cache != nil)
		})
		read := data.facts
		acct.Skipped += read.skipped
		switch read.outcome {
		case readDone:
			acct.Read++
			for _, path := range fl.recordedPaths {
				stop := PiModelStop{SessionID: read.id, Completed: read.completed, Model: read.finalModel, At: read.finalAt}
				if read.modelError != "" {
					class := classifyPiModelError(read.modelError, read.modelErrorReason)
					stop.Detail = modelErrorDetail(read.modelError)
					stop.Class = class.Class
					stop.Retry = class.Class == "connection"
					stop.InFlight = read.inFlight
				}
				// Only a connection failure outlives the start of a new turn.
				if read.modelError != "" && (stop.Retry || !stop.InFlight) || stop.Completed {
					stops[path] = stop
				}
			}
		case readUnverified:
			acct.Unverified++
			s := sessions[read.id]
			if s == nil {
				s = &Session{Harness: Pi, ID: read.id}
				sessions[read.id] = s
			}
			s.Unknown = read.unknown
			if unknown == "" {
				unknown = s.Unknown
			}
		}
		if read.file == nil {
			continue
		}
		path := filepath.Clean(fl.path)
		entries.files[path] = read.file
		a := entries.attrs.session(read.id)
		if a.filePath == "" {
			a.filePath = path
		}
		for i := range read.counts {
			entries.add(path, &read.counts[i])
		}
		if len(read.prompts) > 0 {
			s := sessions[read.id]
			if s == nil {
				s = &Session{Harness: Pi, ID: read.id}
				sessions[read.id] = s
			}
			s.prompts = append(s.prompts, read.prompts...)
		}
	}
	for i := range entries.list {
		c := &entries.list[i]
		id := entries.owner(c)
		s := sessions[id]
		if s == nil {
			s = &Session{Harness: Pi, ID: id}
			sessions[id] = s
		}
		ev, identity := c.count.toEvent()
		s.events = append(s.events, ev)
		a := entries.attrs.session(id)
		a.events = append(a.events, identity)
	}
	acct.Sessions = identifySessions(acct.Home, sortedSessions(sessions), entries.attrs)
	reason := piNoLimits
	if unknown != "" {
		reason = SessionFormatUnknown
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
	list  []piOccurrence
	attrs sessionAttributions
}

// piFile is one verified session file: its session, the path of the file
// it was forked from, and whether it was read to the end.
type piFile struct {
	id, parent string
	complete   bool
}

type piCount struct {
	ev       event
	identity sessionIdentity
}

// Keep the first compact file row until fork ownership is known. Expanding
// it here would keep a second full set of events alive during attribution.
type piOccurrence struct {
	count *piFileCount
	first string
	in    map[string]bool
}

func (e *piEntries) add(path string, count *piFileCount) {
	if count.id != "" {
		k := piEntry{count.id, count.at}
		if i, ok := e.index[k]; ok {
			c := &e.list[i]
			if c.first != path {
				if c.in == nil {
					c.in = map[string]bool{c.first: true}
				}
				c.in[path] = true
			}
			return
		}
		e.index[k] = len(e.list)
	}
	e.list = append(e.list, piOccurrence{count: count, first: path})
}

// owner is the session that wrote the entry, or "" while that is unknown.
// An entry without an id cannot be followed, so it stays with its file.
func (e *piEntries) owner(c *piOccurrence) string {
	path := c.first
	for hops := 0; hops < 64; hops++ {
		f := e.files[path]
		if c.count.id == "" || f.parent == "" {
			return f.id
		}
		if c.first == f.parent || c.in[f.parent] {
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

type piFileRead struct {
	id, unknown      string
	modelError       string
	modelErrorReason string
	finalModel       string
	finalAt          time.Time
	completed        bool
	inFlight         bool
	stopSkipped      int // the skipped lines before the last message row
	file             *piFile
	outcome          readOutcome
	skipped          int
	prompts          []prompt
	counts           []piFileCount
	provider         string
}

type piFileCount struct {
	id       string
	model    string
	provider string
	at       int64
	counts   [6]int64 // In, Out, CacheRead, CacheWrite, CacheWrite5m, CacheWrite1h
	cost     float64
	costKind uint8 // 0=none, 1=catalog estimate, 2=provider-billed
}

func (c piFileCount) toEvent() (event, sessionIdentity) {
	counts := Counts{
		In:                   c.counts[0],
		Out:                  c.counts[1],
		CacheRead:            c.counts[2],
		CacheWrite:           c.counts[3],
		CacheWrite5m:         c.counts[4],
		CacheWrite1h:         c.counts[5],
		CacheWriteUnknownTTL: max(0, c.counts[3]-c.counts[4]-c.counts[5]),
	}
	if c.costKind != 0 {
		cost := c.cost
		counts.Cost = &cost
		if c.costKind == 2 {
			counts.CostKind = "provider-billed"
		} else {
			counts.CostKind = "catalog estimate"
		}
	}
	return event{
		at:     time.Unix(0, c.at).UTC(),
		model:  c.model,
		Counts: counts,
	}, sessionIdentity{provider: c.provider}
}

func (r piFileRead) cacheBytes() int64 {
	n := int64(cap(r.counts))*int64(unsafe.Sizeof(piFileCount{})) + int64(cap(r.prompts))*int64(unsafe.Sizeof(prompt{}))
	for _, c := range r.counts {
		n += int64(len(c.id))
	}
	return n
}

func parsePiUsage(raw []byte, since time.Time, provider string) (string, piCount, bool) {
	var l piLine
	if json.Unmarshal(raw, &l) != nil || l.Type != "message" || l.Message.Role != "assistant" || l.Message.Usage == nil || l.Timestamp.Before(since) {
		return "", piCount{}, false
	}
	if l.Message.Provider != "" {
		provider = l.Message.Provider
	}
	u := l.Message.Usage
	w5m, w1h, wUnk := splitCacheWrite(u.CacheWrite, nil, u.CacheWrite1h)
	c := Counts{
		In: u.In, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite,
		CacheWrite5m: w5m, CacheWrite1h: w1h, CacheWriteUnknownTTL: wUnk,
		Out: u.Out,
	}
	if u.Cost != nil && (u.Cost.Total != 0 || u.Cost.TotalFromProvider) {
		total := u.Cost.Total
		c.Cost, c.CostKind = &total, "catalog estimate"
		if u.Cost.TotalFromProvider {
			c.CostKind = "provider-billed"
		}
	}
	return l.ID, piCount{identity: sessionIdentity{provider: piProvider(provider)}, ev: event{at: l.Timestamp, model: l.Message.Model, Counts: c}}, true
}

// observeTurn keeps how the last turn ended. Only message rows change it: the
// harness also appends bookkeeping rows after a failed turn. A user row opens
// a turn, so it leaves an earlier failure unresolved until an answer arrives.
func (r *piFileRead) observeTurn(raw []byte) {
	var row struct {
		Type      string
		Timestamp string
		Message   struct{ Role, Model, StopReason, ErrorMessage string }
		Error     string
	}
	if json.Unmarshal(raw, &row) != nil || row.Type != "message" {
		return
	}
	switch row.Message.Role {
	case "user":
		r.completed, r.inFlight = false, true
	case "assistant":
		r.finalModel = row.Message.Model
		r.finalAt, _ = time.Parse(time.RFC3339Nano, row.Timestamp)
		r.modelError, r.modelErrorReason, r.inFlight = "", "", false
		if row.Message.StopReason == "error" {
			r.modelError, r.modelErrorReason = row.Message.ErrorMessage, row.Error
		}
		// Tool use ends the assistant message, not the turn.
		r.completed = row.Message.StopReason == "stop"
	default:
		return
	}
	r.stopSkipped = r.skipped
}

func readPiSession(f *os.File, since time.Time, eligible Eligible, b *budget, previous *transcript[piFileRead], caching bool) transcript[piFileRead] {
	data := transcript[piFileRead]{window: readWindow{since: since}}
	r := b.header(f)
	line, _ := readLine(r, b)
	var h piHeader
	if line == nil || json.Unmarshal(line, &h) != nil || h.Type != "session" || h.ID == "" || h.Cwd == "" {
		return data
	}
	data.cwd, data.inProject = h.Cwd, eligible(h.Cwd)
	read := &data.facts
	if !data.inProject {
		data.cacheable = true
		read.outcome = readDone
		return data
	}
	read.id, read.finalAt = h.ID, time.Time{}
	read.completed = false
	if string(h.Version) != strconv.Itoa(piFormat) {
		// An unsupported or non-integer version reports a fixed diagnostic.
		read.unknown = "pi session version is not verified"
		read.outcome = readUnverified
		data.cacheable = true
		return data
	}
	info, err := f.Stat()
	if err != nil {
		return data
	}
	file := &piFile{id: h.ID}
	if h.ParentSession != "" {
		file.parent = filepath.Clean(h.ParentSession)
	}
	data.start = seekWindow(f, info.Size(), since, b, &data.window)
	off := data.start
	if previous != nil && previous.cwd == h.Cwd && previous.facts.id == h.ID &&
		previous.facts.file.parent == file.parent {
		off = data.resumeFrom(f, previous, b)
		read.counts, read.prompts = slices.Clip(read.counts), slices.Clip(read.prompts)
	}
	read.file = file
	var intern stringInterner
	before := b.bytes
	end := scan(f, off, piScanKeys, b, &read.skipped, func(raw []byte) bool {
		read.observeTurn(raw)
		if bytes.Contains(raw, []byte(`"model_change"`)) {
			var change struct {
				Type     string
				Provider string
			}
			if json.Unmarshal(raw, &change) == nil && change.Type == "model_change" {
				read.provider = intern.intern(change.Provider)
				return true
			}
		}
		if bytes.Contains(raw, piUserKey) {
			if p, ok := parsePiPrompt(raw, since); ok {
				read.prompts = append(read.prompts, p)
				data.window.include(p.at)
			}
			return true
		}
		id, c, ok := parsePiUsage(raw, since, read.provider)
		if !ok {
			return true
		}
		fc := piFileCount{
			id:       id,
			model:    intern.intern(c.ev.model),
			provider: intern.intern(c.identity.provider),
			at:       c.ev.at.UnixNano(),
			counts:   [6]int64{c.ev.In, c.ev.Out, c.ev.CacheRead, c.ev.CacheWrite, c.ev.CacheWrite5m, c.ev.CacheWrite1h},
		}
		if c.ev.Cost != nil {
			fc.cost = *c.ev.Cost
			if c.ev.CostKind == "provider-billed" {
				fc.costKind = 2
			} else {
				fc.costKind = 1
			}
		}
		read.counts = append(read.counts, fc)
		data.window.include(c.ev.at)
		return true
	})
	if read.skipped != read.stopSkipped {
		// A line that was not read can hold the answer that ended the stop.
		read.modelError, read.completed = "", false
	}
	read.counts = shrinkSlice(read.counts)
	read.prompts = shrinkSlice(read.prompts)
	file.complete = end.done
	read.outcome = readIncomplete
	if end.done {
		read.outcome = readDone
	}
	data.finish(f, end, caching)
	data.prefixBytes = before - b.bytes + off - data.start
	return data
}
