package usage

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// claudeLine is the part of a Claude Code transcript line the reader keeps.
// Subagent files carry their parent's sessionId, so a subagent's spend rolls
// up to the parent by a recorded field. One API message is written once per
// content block, each row carrying the usage so far, so each message.id
// counts once, at its last row.
type claudeLine struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	SessionID string    `json:"sessionId"`
	Cwd       string    `json:"cwd"`
	Version   string    `json:"version"`
	// IsAPIErrorMessage and the model "<synthetic>" mark turns Claude Code
	// wrote itself, such as API errors: no request was served.
	IsAPIErrorMessage bool `json:"isApiErrorMessage"`
	Message           struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			In         int64 `json:"input_tokens"`
			CacheRead  int64 `json:"cache_read_input_tokens"`
			CacheWrite int64 `json:"cache_creation_input_tokens"`
			Out        int64 `json:"output_tokens"`
			// CacheCreation splits the cache writes by lifetime.
			CacheCreation *struct {
				FiveMinute *int64 `json:"ephemeral_5m_input_tokens"`
				OneHour    *int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
		} `json:"usage"`
	} `json:"message"`
	QuotaLimits *struct {
		Status        string `json:"status"`
		ResetsAt      int64  `json:"resetsAt"`
		RateLimitType string `json:"rateLimitType"`
	} `json:"quotaLimits"`
	// RequestID with message.id identifies one API response across the
	// session files of a home.
	RequestID string `json:"requestId"`
}

var claudeUsageKeys = [][]byte{[]byte(`"usage"`), []byte(`"quotaLimits"`)}

// claudePromptLine is the part of a transcript's user row the prompt
// reader keeps. A person's (or AMQ's) typed prompt arrives as a string
// content or a text block; tool results, hook attachments, sidechain rows
// and system notes are not prompts, and their fields mark them.
type claudePromptLine struct {
	Type             string    `json:"type"`
	Timestamp        time.Time `json:"timestamp"`
	SessionID        string    `json:"sessionId"`
	Version          string    `json:"version"`
	AccountUUID      string    `json:"accountUuid"`
	OrganizationUUID string    `json:"organizationUuid"`
	IsMeta           bool      `json:"isMeta"`
	// IsSidechain marks subagent transcripts, whose prompts are the
	// subagent's tasking, not the seat's.
	IsSidechain bool `json:"isSidechain"`
	Message     struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// claudeCwd extracts a transcript line's working directory.
func claudeCwd(line []byte) (string, bool) {
	if !bytes.Contains(line, []byte(`"cwd"`)) {
		return "", false
	}
	var l struct {
		Cwd string `json:"cwd"`
	}
	if json.Unmarshal(line, &l) != nil || l.Cwd == "" {
		return "", false
	}
	return l.Cwd, true
}

// ClaudeRelayOff is what the account shows without a plan figure: Claude
// Code writes plan usage only to its status line.
const ClaudeRelayOff = "limit unknown (status line relay off)"

// claudeUserKey gates the prompt pass: a transcript's user rows carry it,
// and so do a few assistant rows through quoted words, which the parse
// then drops.
var claudeUserKey = []byte(`"type":"user"`)

// claudeToolResultKey marks a tool_result row without a decode. Inside a
// JSON string every quote is escaped, so the raw bytes can appear only as
// structural JSON: a row carrying them is a tool result, whatever its
// other fields say. The bulk of a transcript's user rows carry tool
// results, often megabytes each; decoding them only to drop them was the
// scan's largest avoidable cost.
var claudeToolResultKey = []byte(`"tool_use_id"`)

var claudeKeys = append(append([][]byte{}, claudeUsageKeys...), claudeUserKey, []byte(`"accountUuid"`), []byte(`"organizationUuid"`))

// claudeScanKeys adds the tool-result marker to the scan gate: a user row
// holding it is skipped by the byte check in the scan callback before any
// decode, so scan must not drop it for lacking a kept key.
var claudeScanKeys = append(append([][]byte{}, claudeKeys...), claudeToolResultKey)

// claudeAssistantKey gates the spend pass: only assistant rows carry the
// fields the decode keeps, and most remaining scan lines are user rows
// already dropped by the checks above.
var claudeAssistantKey = []byte(`"type":"assistant"`)

// parseClaudePrompt reads one user row: a typed prompt of the session, or
// one of the rows Claude Code writes itself, which are not prompts. The
// row's text is inspected here and never kept: only the class and the time
// are recorded. An unverified version reads no prompts, as it counts no
// tokens.
func parseClaudePrompt(raw []byte, since time.Time) (claudeFact, bool) {
	var l claudePromptLine
	if json.Unmarshal(raw, &l) != nil || l.Type != "user" || l.SessionID == "" {
		return claudeFact{}, false
	}
	fact := claudeFact{id: l.SessionID, at: l.Timestamp}
	if l.AccountUUID != "" && l.OrganizationUUID != "" {
		fact.remote = RemoteKey(Claude, l.AccountUUID+"\x00"+l.OrganizationUUID)
		fact.org = RemoteKey(Claude, l.OrganizationUUID)
	}
	if l.IsMeta || l.IsSidechain || l.Timestamp.Before(since) {
		return fact, fact.remote != ""
	}
	if !claudeVersions.has(l.Version) {
		fact.unknown = unsupported("Claude Code", l.Version)
		return fact, true
	}
	class, ok := claudePromptClass(l.Message.Content)
	fact.class = class
	return fact, ok || fact.remote != ""
}

// claudePromptClass classes a user row's content: the text a person or
// the wake typed starts a turn, string or text block, classed by the wake
// matcher; a text block beside any other block (an image) is a typed row
// too. Tool results, tool-invocation arrays and anything Claude Code wrote
// itself are not turn-starting rows.
func claudePromptClass(content json.RawMessage) (promptClass, bool) {
	var text string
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
			if b.Type == "text" {
				text += b.Text
				continue
			}
			// A tool result, or a typed row that carries an image beside
			// its text. A row with text and no tool_result answers no
			// tool call, so it opened a turn.
			if b.Type == "tool_result" || text == "" {
				return "", false
			}
		}
	}
	return harnessClass(text)
}

// harnessClass classes one turn-starting row's text through the wake
// matcher, which owns wrapper unwrapping and the wake's line shapes.
func harnessClass(text string) (promptClass, bool) {
	switch harness.WakeTurnClass(text) {
	case harness.Doorbell:
		return promptDoorbell, true
	case harness.Other:
		return promptOther, true
	}
	return promptOwner, true
}

// events aligns with the native session's response rows. marks belongs
// to filePath, the native transcript used for status-line readings.
type sessionAttribution struct {
	events   []sessionIdentity
	native   []bool
	marks    []IdentityMark
	filePath string
}

type sessionIdentity struct{ provider, remoteKey, orgKey string }

func compareIdentity(a, b sessionIdentity) int {
	return cmp.Or(strings.Compare(a.provider, b.provider), strings.Compare(a.remoteKey, b.remoteKey), strings.Compare(a.orgKey, b.orgKey))
}

type sessionAttributions map[string]*sessionAttribution

func (byID sessionAttributions) session(id string) *sessionAttribution {
	a := byID[id]
	if a == nil {
		a = &sessionAttribution{}
		byID[id] = a
	}
	return a
}

// originals is in native session ID order. Within each session the same
// identity order breaks ties for the earliest response and orders the report.
func identifySessions(home string, originals []Session, identities sessionAttributions) []Session {
	var result []Session
	identified := map[string]bool{}
	for _, orig := range originals {
		a := identities.session(orig.ID)
		parts := make(map[sessionIdentity][]event)
		var carrier sessionIdentity
		var earliest time.Time
		singleIdentity := len(orig.events) > 0
		if singleIdentity {
			firstID := a.events[0]
			for j := 1; j < len(orig.events); j++ {
				if a.events[j] != firstID {
					singleIdentity = false
					break
				}
			}
			if singleIdentity {
				carrier = firstID
				parts[firstID] = orig.events
			}
		}
		if !singleIdentity {
			for j, ev := range orig.events {
				id := a.events[j]
				parts[id] = append(parts[id], ev)
				if j == 0 || ev.at.Before(earliest) || ev.at.Equal(earliest) && compareIdentity(id, carrier) < 0 {
					carrier, earliest = id, ev.at
				}
			}
		}
		if len(parts) == 0 && (len(orig.prompts) > 0 || orig.Unknown != "") {
			switch orig.Harness {
			case Claude:
				carrier.provider = "anthropic"
			case Codex:
				carrier.provider = "openai"
			case Pi:
				carrier.provider = "pi"
			case Agy:
				carrier.provider = "agy"
			}
			parts[carrier] = nil
		}
		for _, id := range slices.SortedFunc(maps.Keys(parts), compareIdentity) {
			s := Session{
				Harness: orig.Harness, ID: orig.ID, Unknown: orig.Unknown,
				events:   parts[id],
				Provider: id.provider, RemoteKey: id.remoteKey, OrgKey: id.orgKey,

				FilePath: a.filePath, IdentityMarks: slices.Clone(a.marks),
			}
			if id.remoteKey != "" {
				identified[id.provider] = true
				s.AccountKey = AccountKey(orig.Harness, id.provider, home, id.remoteKey)
			}
			if id == carrier {
				s.prompts = orig.prompts
				if len(parts) > 1 {
					s.turnEvents = orig.events
				}
			} else {
				s.promptsElsewhere = len(orig.prompts) > 0
			}
			result = append(result, s)
		}
	}
	homeKeys := map[string]string{}
	for i := range result {
		s := &result[i]
		if s.RemoteKey != "" {
			continue
		}
		key, ok := homeKeys[s.Provider]
		if !ok {
			key = AccountKey(s.Harness, s.Provider, home, "")
			if identified[s.Provider] {
				key += "#unattributed"
			}
			homeKeys[s.Provider] = key
		}
		s.AccountKey = key
	}
	return result
}

type claudeFact struct {
	id, message, response, unknown string
	request                        string
	remote, org                    string
	at                             time.Time
	class                          promptClass
	spend                          event
	reached                        *Limit
	unsupportedUsage               bool
}

type claudeRowExtra struct {
	unknown string
	reached *Limit
}

// claudeRow is the compact cached representation of a parsed Claude transcript
// row. Rare diagnostics (unverified version, quota rejection) live behind extra
// and repeated identifiers are interned per file.
type claudeRow struct {
	id        string
	message   string
	request   string
	model     string
	remoteKey string
	orgKey    string
	extra     *claudeRowExtra
	at        int64
	counts    [6]int64 // In, Out, CacheRead, CacheWrite, CacheWrite5m, CacheWrite1h
	class     uint8    // 0="", 1=owner, 2=doorbell, 3=other
	hasAt     bool
}

func encodePromptClass(c promptClass) uint8 {
	switch c {
	case promptOwner:
		return 1
	case promptDoorbell:
		return 2
	case promptOther:
		return 3
	default:
		return 0
	}
}

func decodePromptClass(v uint8) promptClass {
	switch v {
	case 1:
		return promptOwner
	case 2:
		return promptDoorbell
	case 3:
		return promptOther
	default:
		return ""
	}
}

func (r claudeRow) time() time.Time {
	if !r.hasAt {
		return time.Time{}
	}
	return time.Unix(0, r.at).UTC()
}

func (r claudeRow) identity() sessionIdentity {
	return sessionIdentity{provider: "anthropic", remoteKey: r.remoteKey, orgKey: r.orgKey}
}

func (r claudeRow) event() event {
	return event{
		at:    r.time(),
		model: r.model,
		Counts: Counts{
			In:                   r.counts[0],
			Out:                  r.counts[1],
			CacheRead:            r.counts[2],
			CacheWrite:           r.counts[3],
			CacheWrite5m:         r.counts[4],
			CacheWrite1h:         r.counts[5],
			CacheWriteUnknownTTL: max(0, r.counts[3]-r.counts[4]-r.counts[5]),
		},
	}
}

type claudeFile struct {
	header  [sha256.Size]byte
	rows    []claudeRow
	owners  map[string]sessionIdentity
	outcome readOutcome
	skipped int
}

func (f claudeFile) cacheBytes() int64 {
	n := int64(cap(f.rows)) * int64(unsafe.Sizeof(claudeRow{}))
	for _, r := range f.rows {
		n += int64(len(r.message) + len(r.request))
		if r.extra != nil {
			n += int64(unsafe.Sizeof(claudeRowExtra{})) + int64(len(r.extra.unknown))
		}
	}
	return n
}

// The status-line timeline belongs to one native file. A copy can
// contribute spend without extending another file's identity history.
func (a *sessionAttribution) observeClaudeRow(path string, row claudeRow) {
	if a.filePath == "" {
		a.filePath = path
	}
	if path != a.filePath || row.remoteKey == "" || !row.hasAt {
		return
	}
	if n := len(a.marks); n > 0 {
		last := a.marks[n-1]
		if last.RemoteKey == row.remoteKey && last.OrgKey == row.orgKey {
			return
		}
	}
	a.marks = append(a.marks, IdentityMark{At: row.time(), RemoteKey: row.remoteKey, OrgKey: row.orgKey})
}

func readClaude(acct *Account, files []file, now time.Time, eligible Eligible, b *budget, cache map[string]transcript[claudeFile]) {
	acct.LimitObservations = []LimitObservation{}
	type claudeRejectionObservation struct {
		provider, remote string
		native           bool
		session          string
		limit            Limit
	}
	var rejections []claudeRejectionObservation
	sessions := map[string]*Session{}
	attrs := sessionAttributions{}
	// seen holds each counted message's index in its session's events. It keys
	// rows with no request id.
	seen := map[string]map[string]int{}
	// seenByRequest keys a spend row by (message id, request id) home-wide. A
	// row that carries a request id is one event per home, owned by the
	// session that visits it first; the newest row is its value.
	seenByRequest := map[string]struct {
		session string
		index   int
	}{}
	var reached *Limit
	var soleOwner string
	ownerEvidenceComplete := true
	var unknown string
	since := now.Add(-span)
	session := func(id string) *Session {
		s := sessions[id]
		if s == nil {
			s = &Session{Harness: Claude, ID: id}
			sessions[id] = s
		}
		return s
	}
	for i := range files {
		if b.spent() {
			break
		}
		fl := &files[i]
		data := loadTranscript(cache, fl.path, since, eligible, b, fl.open, func(f *os.File, previous *transcript[claudeFile]) transcript[claudeFile] {
			return readClaudeFile(f, since, eligible, b, previous, cache != nil)
		})
		file := data.facts
		acct.Skipped += file.skipped
		switch file.outcome {
		case readDone:
			acct.Read++
		case readUnverified:
			acct.Unverified++
		}
		nativeFile := edge.ClaudeSubagentSession(fl.path) == ""
		if nativeFile && (!data.inProject || data.start != 0 || file.outcome != readDone || file.skipped != 0) {
			ownerEvidenceComplete = false
		}
		for _, row := range file.rows {
			rowAt := row.time()
			rowIdentity := row.identity()
			if nativeFile {
				if id := row.remoteKey; id != "" && (!row.hasAt || !rowAt.Before(since)) {
					if soleOwner != "" && id != soleOwner {
						ownerEvidenceComplete = false
					}
					soleOwner = id
				}
				attrs.session(row.id).observeClaudeRow(fl.path, row)
			}
			if row.extra != nil && row.extra.unknown != "" {
				s := session(row.id)
				if s.Unknown == "" {
					s.Unknown = row.extra.unknown
				}
				if unknown == "" {
					unknown = s.Unknown
				}
				continue
			}
			if class := decodePromptClass(row.class); class != "" {
				s := session(row.id)
				s.prompts = append(s.prompts, prompt{at: rowAt, class: class})
				continue
			}
			if row.extra != nil && row.extra.reached != nil {
				rejections = append(rejections, claudeRejectionObservation{
					provider: rowIdentity.provider, remote: rowIdentity.remoteKey,
					native: nativeFile, session: row.id, limit: *row.extra.reached,
				})
				if reached == nil || rowAt.After(reached.AsOf) {
					reached = row.extra.reached
				}
			}
			if row.message == "" {
				continue
			}
			spend := row.event()
			if row.request != "" {
				key := row.message + "\x00" + row.request
				if existing, ok := seenByRequest[key]; ok {
					s := sessions[existing.session]
					if !spend.at.Before(s.events[existing.index].at) {
						s.events[existing.index] = spend
					}
					s.events[existing.index].nonNative = s.events[existing.index].nonNative && !nativeFile
					continue
				}
				s := session(row.id)
				seenByRequest[key] = struct {
					session string
					index   int
				}{session: row.id, index: len(s.events)}
				s.events = append(s.events, spend)
				s.events[len(s.events)-1].nonNative = !nativeFile
				a := attrs.session(s.ID)
				a.events = append(a.events, rowIdentity)
				a.native = append(a.native, nativeFile)
				continue
			}
			ids := seen[row.id]
			if ids == nil {
				ids = map[string]int{}
				seen[row.id] = ids
			}
			s := session(row.id)
			if i, ok := ids[row.message]; ok {
				if !spend.at.Before(s.events[i].at) {
					s.events[i] = spend
				}
				s.events[i].nonNative = s.events[i].nonNative && !nativeFile
				continue
			}
			ids[row.message] = len(s.events)
			s.events = append(s.events, spend)
			a := attrs.session(s.ID)
			a.events = append(a.events, rowIdentity)
			a.native = append(a.native, nativeFile)
		}
	}
	resolveSubagentIdentities(sortedSessions(sessions), attrs)
	if ownerEvidenceComplete && acct.Read == acct.Files {
		acct.SoleClaudeOwner = soleOwner
	}
	acct.Sessions = identifySessions(acct.Home, sortedSessions(sessions), attrs)
	ownedRejections := map[string]bool{}
	for _, observation := range rejections {
		identity := sessionIdentity{provider: observation.provider, remoteKey: observation.remote}
		if !observation.native {
			identity = sessionIdentity{}
			marks := attrs.session(observation.session).marks
			for i := len(marks) - 1; i >= 0; i-- {
				mark := marks[i]
				if !mark.At.After(observation.limit.AsOf) {
					identity = sessionIdentity{provider: "anthropic", remoteKey: mark.RemoteKey, orgKey: mark.OrgKey}
					break
				}
			}
		}
		if identity.provider == "" {
			identity.provider = "anthropic"
		}
		acct.LimitObservations = append(acct.LimitObservations, LimitObservation{
			Provider: identity.provider, RemoteKey: identity.remoteKey, Limit: observation.limit,
		})
		if identity.remoteKey != "" {
			ownedRejections[identity.provider+"\x00"+identity.remoteKey] = true
		}
	}
	diagnostics := map[string]bool{}
	for _, session := range acct.Sessions {
		provider := session.Provider
		if provider == "" {
			provider = "anthropic"
		}
		key := provider + "\x00" + session.RemoteKey
		if !ownedRejections[key] && !diagnostics[key] {
			acct.LimitObservations = append(acct.LimitObservations, claudeLimitDiagnostic(session.RemoteKey))
			diagnostics[key] = true
		}
	}
	acct.LimitObservations = newestLimitObservations(acct.LimitObservations)
	// A rejection names a limit only while its reset is ahead.
	switch {
	case reached != nil && reached.ResetsAt.After(now):
		acct.Limits = append(acct.Limits, *reached)
	case unknown != "":
		acct.Limits = append(acct.Limits, Limit{Kind: "unknown", Source: "none", Reason: SessionFormatUnknown})
	default:
		acct.Limits = append(acct.Limits, Limit{Kind: "unknown", Source: "none", Reason: ClaudeRelayOff})
	}
}

// Child events inherit the native parent's account in force at row time.
func resolveSubagentIdentities(originals []Session, attrs sessionAttributions) {
	for _, orig := range originals {
		a := attrs.session(orig.ID)
		if a.filePath == "" || len(a.marks) == 0 {
			continue
		}
		for eventIndex, event := range orig.events {
			if a.native[eventIndex] || a.events[eventIndex].remoteKey != "" {
				continue
			}
			for markIndex := len(a.marks) - 1; markIndex >= 0; markIndex-- {
				mark := a.marks[markIndex]
				if !mark.At.After(event.at) {
					a.events[eventIndex] = sessionIdentity{provider: "anthropic", remoteKey: mark.RemoteKey, orgKey: mark.OrgKey}
					break
				}
			}
		}
	}
}

func readClaudeFile(f *os.File, since time.Time, eligible Eligible, b *budget, previous *transcript[claudeFile], caching bool) transcript[claudeFile] {
	data := transcript[claudeFile]{window: readWindow{since: since}}
	info, err := f.Stat()
	if err != nil {
		return data
	}
	cwd, found, err := headField(f, b, func(line []byte) (string, bool) {
		cwd, ok := claudeCwd(line)
		if ok && caching {
			data.facts.header = sha256.Sum256(line)
		}
		return cwd, ok
	})
	if err != nil || !found {
		return data
	}
	data.cwd, data.inProject = cwd, eligible(cwd)
	if !data.inProject {
		data.cacheable = true
		data.facts.outcome = readDone
		return data
	}
	data.start = seekWindow(f, info.Size(), since, b, &data.window)
	off := data.start
	file := &data.facts
	if previous != nil && previous.facts.header == file.header {
		off = data.resumeFrom(f, previous, b)
		file.rows = slices.Clip(file.rows)
	}
	file.owners = maps.Clone(file.owners)
	if file.owners == nil {
		file.owners = make(map[string]sessionIdentity)
	}
	var intern stringInterner
	before := b.bytes
	end := scan(f, off, claudeScanKeys, b, &file.skipped, func(raw []byte) bool {
		fact, ok := parseClaudeFact(raw, since)
		if ok {
			id := intern.intern(fact.id)
			if fact.remote != "" && fact.org != "" {
				file.owners[id] = sessionIdentity{
					provider:  "anthropic",
					remoteKey: intern.intern(fact.remote),
					orgKey:    intern.intern(fact.org),
				}
			}
			owner := file.owners[id]
			row := claudeRow{
				id:        id,
				message:   fact.message,
				request:   fact.request,
				model:     intern.intern(fact.spend.model),
				remoteKey: intern.intern(owner.remoteKey),
				orgKey:    intern.intern(owner.orgKey),
				counts:    [6]int64{fact.spend.In, fact.spend.Out, fact.spend.CacheRead, fact.spend.CacheWrite, fact.spend.CacheWrite5m, fact.spend.CacheWrite1h},
				class:     encodePromptClass(fact.class),
			}
			if !fact.at.IsZero() {
				row.at, row.hasAt = fact.at.UnixNano(), true
			}
			if fact.unknown != "" || fact.reached != nil {
				row.extra = &claudeRowExtra{unknown: intern.intern(fact.unknown), reached: fact.reached}
			}
			file.rows = append(file.rows, row)
			if !fact.at.IsZero() {
				data.window.include(fact.at)
			}
			if fact.unknown != "" {
				file.outcome = readUnverified
			}
		}
		return true
	})
	file.rows = shrinkSlice(file.rows)
	if file.outcome != readUnverified {
		file.outcome = readIncomplete
		if end.done {
			file.outcome = readDone
		}
	}
	data.finish(f, end, caching)
	data.prefixBytes = before - b.bytes + off - data.start
	return data
}

func parseClaudeFact(raw []byte, since time.Time) (claudeFact, bool) {
	if bytes.Contains(raw, claudeUserKey) && !bytes.Contains(raw, claudeToolResultKey) {
		return parseClaudePrompt(raw, since)
	}
	if bytes.Contains(raw, []byte(`"accountUuid"`)) && bytes.Contains(raw, []byte(`"organizationUuid"`)) {
		var id struct {
			Type      string    `json:"type"`
			Timestamp time.Time `json:"timestamp"`
			SessionID string    `json:"sessionId"`
			Account   string    `json:"accountUuid"`
			Org       string    `json:"organizationUuid"`
		}
		if json.Unmarshal(raw, &id) == nil && (id.Type == "user" || id.Type == "session-owner") && id.Account != "" && id.Org != "" && id.SessionID != "" {
			return claudeFact{id: id.SessionID, at: id.Timestamp, remote: RemoteKey("claude", id.Account+"\x00"+id.Org), org: RemoteKey("claude", id.Org)}, true
		}
	}

	if !bytes.Contains(raw, claudeAssistantKey) {
		return claudeFact{}, false
	}
	var l claudeLine
	if json.Unmarshal(raw, &l) != nil || l.Type != "assistant" || l.SessionID == "" || l.Timestamp.Before(since) {
		return claudeFact{}, false
	}
	fact := claudeFact{id: l.SessionID, at: l.Timestamp}
	hasUsage := l.Message.Usage != nil && l.Message.ID != "" && !l.IsAPIErrorMessage && l.Message.Model != "<synthetic>"
	hasResponse := l.Message.Usage != nil && l.Message.ID != ""
	if hasResponse {
		u := l.Message.Usage
		fact.response = l.Message.ID
		fact.request = l.RequestID
		var fiveMin, oneHour *int64
		if u.CacheCreation != nil {
			fiveMin, oneHour = u.CacheCreation.FiveMinute, u.CacheCreation.OneHour
		}
		w5m, w1h, wUnk := splitCacheWrite(u.CacheWrite, fiveMin, oneHour)
		fact.spend = event{at: l.Timestamp, model: l.Message.Model, Counts: Counts{
			In: u.In, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite,
			CacheWrite5m: w5m, CacheWrite1h: w1h, CacheWriteUnknownTTL: wUnk,
			Out: u.Out,
		}}
	}
	// An unverified version contributes neither usage nor limits to the live
	// Cost view. History retains its response and marks the version unknown.
	if !claudeVersions.has(l.Version) {
		fact.unknown = unsupported("Claude Code", l.Version)
		fact.unsupportedUsage = hasResponse
		return fact, true
	}
	if q := l.QuotaLimits; q != nil && q.Status == "rejected" && q.ResetsAt > 0 {
		at := time.Unix(q.ResetsAt, 0)
		fact.reached = &Limit{Kind: "reached", Name: q.RateLimitType, ResetsAt: &at, AsOf: l.Timestamp, Source: "transcript-rejection"}
	}
	if hasUsage {
		fact.message = l.Message.ID
	}
	return fact, fact.message != "" || fact.reached != nil
}
