package usage

import (
	"bytes"
	"encoding/json"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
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
			CacheCreation struct {
				OneHour int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
		} `json:"usage"`
	} `json:"message"`
	QuotaLimits *struct {
		Status        string `json:"status"`
		ResetsAt      int64  `json:"resetsAt"`
		RateLimitType string `json:"rateLimitType"`
	} `json:"quotaLimits"`
}

var claudeUsageKeys = [][]byte{[]byte(`"usage"`), []byte(`"quotaLimits"`)}

// claudePromptLine is the part of a transcript's user row the prompt
// reader keeps. A person's (or AMQ's) typed prompt arrives as a string
// content or a text block; tool results, hook attachments, sidechain rows
// and system notes are not prompts, and their fields mark them.
type claudePromptLine struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	SessionID string    `json:"sessionId"`
	Version   string    `json:"version"`
	IsMeta    bool      `json:"isMeta"`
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

// claudeRelayOff is what the account shows without a plan figure: Claude
// Code writes plan usage only to its status line.
const claudeRelayOff = "limit unknown (status line relay off)"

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

var claudeKeys = append(append([][]byte{}, claudeUsageKeys...), claudeUserKey)

// claudeScanKeys adds the tool-result marker to the scan gate: a user row
// holding it is skipped by the byte check in the scan callback before any
// decode, so scan must not drop it for lacking a kept key.
var claudeScanKeys = append(append([][]byte{}, claudeKeys...), claudeToolResultKey)

// claudeAssistantKey gates the spend pass: only assistant rows carry the
// fields the decode keeps, and most remaining scan lines are user rows
// already dropped by the checks above.
var claudeAssistantKey = []byte(`"type":"assistant"`)

// noteClaudePrompt reads one user row: a typed prompt of the session, or
// one of the rows Claude Code writes itself, which are not prompts. The
// row's text is inspected here and never kept: only the class and the time
// are recorded. An unverified version reads no prompts, as it counts no
// tokens.
func noteClaudePrompt(raw []byte, since time.Time, session func(string) *Session, verified *bool, unknown *string) {
	var l claudePromptLine
	if json.Unmarshal(raw, &l) != nil || l.Type != "user" || l.SessionID == "" || l.IsMeta || l.IsSidechain || l.Timestamp.Before(since) {
		return
	}
	if !claudeVersions.has(l.Version) {
		*verified = false
		s := session(l.SessionID)
		if s.Unknown == "" {
			s.Unknown = unsupported("Claude Code", l.Version)
		}
		if *unknown == "" {
			*unknown = s.Unknown
		}
		return
	}
	class, ok := claudePromptClass(l.Message.Content)
	if !ok {
		return
	}
	s := session(l.SessionID)
	s.prompts = append(s.prompts, prompt{at: l.Timestamp, class: class})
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

func readClaude(acct *Account, files []file, now time.Time, eligible Eligible, b *budget) {
	sessions := map[string]*Session{}
	// seen holds each counted message's index in its session's events.
	seen := map[string]map[string]int{}
	var reached *Limit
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
	for _, fl := range files {
		if b.spent() {
			break
		}
		// A file that cannot be opened or identified stays unread, so the
		// totals say "at least".
		f, err := os.Open(fl.path)
		if err != nil {
			continue
		}
		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			continue
		}
		// Another project's session is read no further than its first
		// working directory.
		cwd, found, err := headField(f, b, claudeCwd)
		if err != nil || !found {
			_ = f.Close()
			continue
		}
		if !eligible(cwd) {
			_ = f.Close()
			acct.Read++
			continue
		}
		verified := true
		done := scan(f, seekWindow(f, info.Size(), since, b), claudeScanKeys, b, &acct.Skipped, func(raw []byte) bool {
			if bytes.Contains(raw, claudeUserKey) && !bytes.Contains(raw, claudeToolResultKey) {
				noteClaudePrompt(raw, since, session, &verified, &unknown)
				return true
			}
			if !bytes.Contains(raw, claudeAssistantKey) {
				return true
			}
			var l claudeLine
			if json.Unmarshal(raw, &l) != nil {
				return true
			}
			if l.Type != "assistant" || l.SessionID == "" || l.Timestamp.Before(since) {
				return true
			}
			// A line of an unverified version is not counted, neither its
			// tokens nor its limit.
			if !claudeVersions.has(l.Version) {
				verified = false
				s := session(l.SessionID)
				if s.Unknown == "" {
					s.Unknown = unsupported("Claude Code", l.Version)
				}
				if unknown == "" {
					unknown = s.Unknown
				}
				return true
			}
			if q := l.QuotaLimits; q != nil && q.Status == "rejected" && q.ResetsAt > 0 {
				at := time.Unix(q.ResetsAt, 0)
				if reached == nil || l.Timestamp.After(reached.AsOf) {
					reached = &Limit{Kind: "reached", Name: q.RateLimitType, ResetsAt: &at, AsOf: l.Timestamp, Source: "transcript-rejection"}
				}
			}
			u := l.Message.Usage
			if u == nil || l.Message.ID == "" || l.IsAPIErrorMessage || l.Message.Model == "<synthetic>" {
				return true
			}
			ids := seen[l.SessionID]
			if ids == nil {
				ids = map[string]int{}
				seen[l.SessionID] = ids
			}
			s := session(l.SessionID)
			e := event{at: l.Timestamp, model: l.Message.Model, Counts: Counts{In: u.In, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, CacheWrite1h: min(u.CacheCreation.OneHour, u.CacheWrite), Out: u.Out}}
			if i, ok := ids[l.Message.ID]; ok {
				s.events[i] = e
				return true
			}
			ids[l.Message.ID] = len(s.events)
			s.events = append(s.events, e)
			return true
		})
		_ = f.Close()
		switch {
		case !verified:
			acct.Unverified++
		case done:
			acct.Read++
		}
	}
	acct.Sessions = sortedSessions(sessions)
	// A rejection names a limit only while its reset is ahead.
	switch {
	case reached != nil && reached.ResetsAt.After(now):
		acct.Limits = append(acct.Limits, *reached)
	case unknown != "":
		acct.Limits = append(acct.Limits, Limit{Kind: "unknown", Source: "none", Reason: "limit unknown (" + unknown + ")"})
	default:
		acct.Limits = append(acct.Limits, Limit{Kind: "unknown", Source: "none", Reason: claudeRelayOff})
	}
}
