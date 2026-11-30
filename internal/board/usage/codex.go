package usage

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"time"
)

// codexMeta is the rollout's session_meta: the thread id, its working
// directory, and the parent thread of a spawned subagent.
type codexMeta struct {
	Type    string `json:"type"`
	Payload struct {
		ID         string          `json:"id"`
		Cwd        string          `json:"cwd"`
		CLIVersion string          `json:"cli_version"`
		Source     json.RawMessage `json:"source"`
	} `json:"payload"`
}

type codexSpawn struct {
	Subagent struct {
		ThreadSpawn struct {
			ParentThreadID string `json:"parent_thread_id"`
		} `json:"thread_spawn"`
	} `json:"subagent"`
}

type codexUsage struct {
	In         int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Out        int64 `json:"output_tokens"`
	Total      int64 `json:"total_tokens"`
}

// codexTokenCount is one token_count event. total_token_usage is the
// thread's cumulative count; consecutive events can repeat it or report an
// older, lower total, so spend is the rise above the highest total so far,
// never a sum of last_token_usage.
type codexTokenCount struct {
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		Type string `json:"type"`
		Info *struct {
			Total codexUsage `json:"total_token_usage"`
			// Last is the newest request's own usage: its input is the
			// prompt size that picks a price tier.
			Last *codexUsage `json:"last_token_usage"`
		} `json:"info"`
		RateLimits *struct {
			Primary   json.RawMessage `json:"primary"`
			Secondary json.RawMessage `json:"secondary"`
			Credits   *struct {
				Balance *string `json:"balance"`
			} `json:"credits"`
			ReachedType *string `json:"rate_limit_reached_type"`
		} `json:"rate_limits"`
	} `json:"payload"`
}

// codexTurn is a turn_context line: the model of the turn's responses.
type codexTurn struct {
	Type    string `json:"type"`
	Payload struct {
		Model string `json:"model"`
	} `json:"payload"`
}

var codexKeys = [][]byte{[]byte(`"token_count"`), []byte(`"turn_context"`)}

// codexUserKey gates the prompt pass: a rollout's user messages carry it.
var codexUserKey = []byte(`"role":"user"`)

var codexScanKeys = append(append([][]byte{}, codexKeys...), codexUserKey)

// codexPromptLine is a rollout's user message: the person's or AMQ's typed
// prompt, or one of the environment rows the CLI injects at the thread's
// start, which are not prompts.
type codexPromptLine struct {
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		Type    string `json:"type"`
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"payload"`
}

// parseCodexPrompt reads one user message row of the thread. The row's text
// is inspected here and never kept: only the class and the time are
// recorded. The environment context rows the CLI writes (they open with
// "# AGENTS.md instructions" or a "<" tag) class other through the wake
// matcher, and no column counts them.
func parseCodexPrompt(raw []byte, since time.Time) (prompt, bool) {
	var l codexPromptLine
	if json.Unmarshal(raw, &l) != nil || l.Payload.Type != "message" || l.Payload.Role != "user" || l.Timestamp.Before(since) {
		return prompt{}, false
	}
	var text string
	image := false
	for _, c := range l.Payload.Content {
		switch c.Type {
		case "input_text":
			text += c.Text
		case "input_image":
			image = true
		default:
			return prompt{}, false
		}
	}
	if text == "" && !image {
		return prompt{}, false
	}
	class, _ := harnessClass(text)
	if text == "" {
		// An image-only row is the person's attachment: a turn-opening
		// prompt, counted in owner.
		class = promptOwner
	}
	return prompt{at: l.Timestamp, class: class}, true
}

// metaLines bounds how far into a rollout the reader looks for its
// session_meta. A rollout without one has no working directory and is never
// eligible.
const metaLines = 16

// backStep is how far the window offset moves back when the first total it
// read is already inside the window, so the delta has its baseline.
const backStep = 4 << 20

// codexAccount collects the account facts across rollouts: the newest event
// wins.
type codexAccount struct {
	balance     string
	balanceAt   time.Time
	newestAt    time.Time
	reached     string
	windowsSeen bool
	// reportSeen is set by any rate limit report, with or without windows.
	reportSeen bool
	// unknown is set when an eligible rollout has an unverified version;
	// its events, limits included, were not read.
	unknown string
}

func readCodex(acct *Account, files []file, now time.Time, eligible Eligible, b *budget, cache map[string]transcript[codexFile]) {
	since := now.Add(-span)
	threads := map[string]*Session{}
	parents := map[string]string{}
	child := map[string]bool{}
	var facts codexAccount
	for i := range files {
		if b.spent() {
			break
		}
		fl := &files[i]
		data := loadTranscript(cache, fl.path, since, eligible, b, fl.open, func(f *os.File, previous *transcript[codexFile]) transcript[codexFile] {
			return readRollout(f, since, eligible, b, previous, cache != nil)
		})
		read := data.facts
		acct.Skipped += read.skipped
		switch read.outcome {
		case readDone:
			acct.Read++
		case readUnverified:
			acct.Unverified++
		}
		if read.parent != "" {
			parents[read.id] = read.parent
			child[read.id] = true
		}
		facts.merge(read.account)
		if read.unknown != "" || len(read.events) > 0 || len(read.prompts) > 0 {
			s := threads[read.id]
			if s == nil {
				s = &Session{Harness: Codex, ID: read.id}
				threads[read.id] = s
			}
			if read.unknown != "" {
				s.Unknown = read.unknown
			}
			s.events = append(s.events, read.events...)
			if !child[read.id] {
				s.prompts = append(s.prompts, read.prompts...)
			}
		}
	}
	// A child thread's spend rolls up to its root through recorded parents;
	// a parent outside the read set still collects it under its own id.
	roots := map[string]*Session{}
	for _, id := range slices.Sorted(maps.Keys(threads)) {
		s := threads[id]
		root := id
		for hops := 0; hops < 64; hops++ {
			p, ok := parents[root]
			if !ok || p == "" {
				break
			}
			root = p
		}
		r := roots[root]
		if r == nil {
			r = &Session{Harness: Codex, ID: root}
			roots[root] = r
		}
		r.events = append(r.events, s.events...)
		if !child[id] {
			// A child's prompts are its tasking, not the seat's; its
			// spend rolled up above into the turn that was open.
			r.prompts = append(r.prompts, s.prompts...)
		}
		if r.Unknown == "" {
			r.Unknown = s.Unknown
		}
	}
	acct.Sessions = sortedSessions(roots)
	if facts.reached != "" {
		acct.Limits = append(acct.Limits, Limit{Kind: "reached", Name: facts.reached, AsOf: facts.newestAt, Source: "rollout"})
	}
	if facts.balance != "" {
		acct.Limits = append(acct.Limits, Limit{Kind: "credits", Name: "credits", Balance: facts.balance, AsOf: facts.balanceAt, Source: "rollout"})
	}
	var reason string
	switch {
	case facts.unknown != "":
		reason = "limit unknown (" + facts.unknown + ")"
	case facts.windowsSeen:
		reason = "plan windows reported; this version does not read them"
	case facts.reportSeen:
		reason = "windows not reported by this plan"
	default:
		reason = "limit unknown (no rate limit report read)"
	}
	acct.Limits = append(acct.Limits, Limit{Kind: "unknown", Name: "windows", Source: "rollout", Reason: reason})
}

// readOutcome is what reading one session file achieved.
type readOutcome int

const (
	// readIncomplete: not read to the end, or not identified.
	readIncomplete readOutcome = iota
	// readDone: read to the end, or identified as another project's.
	readDone
	// readUnverified: an unverified format version; nothing counted.
	readUnverified
)

func (facts *codexAccount) merge(file codexAccount) {
	facts.windowsSeen = facts.windowsSeen || file.windowsSeen
	facts.reportSeen = facts.reportSeen || file.reportSeen
	if file.balanceAt.After(facts.balanceAt) {
		facts.balance, facts.balanceAt = file.balance, file.balanceAt
	}
	if file.newestAt.After(facts.newestAt) {
		facts.reached, facts.newestAt = file.reached, file.newestAt
	}
	if facts.unknown == "" {
		facts.unknown = file.unknown
	}
}

type codexFile struct {
	id, parent, version, unknown string
	outcome                      readOutcome
	skipped                      int
	events                       []event
	prompts                      []prompt
	account                      codexAccount
	last                         codexUsage
	hasTotal                     bool
	model                        string
}

// readRollout reads a rollout's contribution before thread rollup.
func readRollout(f *os.File, since time.Time, eligible Eligible, b *budget, previous *transcript[codexFile], caching bool) transcript[codexFile] {
	data := transcript[codexFile]{window: readWindow{since: since}}
	meta, ok := rolloutMeta(f, b)
	if !ok || meta.Payload.ID == "" || meta.Payload.Cwd == "" {
		return data
	}
	data.cwd, data.inProject = meta.Payload.Cwd, eligible(meta.Payload.Cwd)
	read := &data.facts
	if !data.inProject {
		read.outcome = readDone
		data.cacheable = true
		return data
	}
	read.id, read.version = meta.Payload.ID, meta.Payload.CLIVersion
	var spawn codexSpawn
	if len(meta.Payload.Source) > 0 && json.Unmarshal(meta.Payload.Source, &spawn) == nil {
		if p := spawn.Subagent.ThreadSpawn.ParentThreadID; p != "" && p != read.id {
			read.parent = p
		}
	}
	if !codexVersions.has(read.version) {
		read.unknown = unsupported("Codex", read.version)
		read.account.unknown = read.unknown
		read.outcome = readUnverified
		data.cacheable = true
		return data
	}
	info, err := f.Stat()
	if err != nil {
		return data
	}
	data.start = seekWindow(f, info.Size(), since, b, &data.window)
	off, scanFrom := data.start, data.start
	if previous != nil && previous.cwd == data.cwd && previous.facts.id == read.id &&
		previous.facts.version == read.version && previous.facts.parent == read.parent {
		scanFrom = data.resumeFrom(f, previous, b)
		read.events, read.prompts = slices.Clip(read.events), slices.Clip(read.prompts)
	}
	for {
		baselineMissing := false
		before := b.bytes
		end := scan(f, scanFrom, codexScanKeys, b, &read.skipped, func(raw []byte) bool {
			if bytes.Contains(raw, codexUserKey) {
				if p, ok := parseCodexPrompt(raw, since); ok {
					read.prompts = append(read.prompts, p)
					data.window.include(p.at)
				}
				return true
			}
			var turn codexTurn
			if bytes.Contains(raw, codexKeys[1]) && json.Unmarshal(raw, &turn) == nil && turn.Type == "turn_context" {
				if turn.Payload.Model != "" {
					read.model = turn.Payload.Model
				}
				return true
			}
			var tc codexTokenCount
			if json.Unmarshal(raw, &tc) != nil || tc.Payload.Type != "token_count" {
				return true
			}
			noteRateLimits(tc, &read.account)
			if tc.Payload.Info == nil {
				return true
			}
			if !read.hasTotal && !tc.Timestamp.Before(since) && off > 0 {
				baselineMissing = true
				data.window.include(tc.Timestamp)
				return false
			}
			read.count(tc, since, &data.window)
			return true
		})
		if baselineMissing {
			off = max(0, off-backStep)
			scanFrom = off
			read.events, read.hasTotal, read.model = nil, false, ""
			continue
		}
		read.outcome = readIncomplete
		if end.done {
			read.outcome = readDone
		}
		// A growing file can resume only if it never needed to back up
		// for a baseline. On a rewind, earlier attempts affect prompts
		// and limits, and belong to the current seek result.
		data.finish(f, end, caching && off == data.start)
		data.prefixBytes = before - b.bytes + scanFrom - off
		return data
	}
}

func (read *codexFile) count(tc codexTokenCount, since time.Time, window *readWindow) {
	cur := tc.Payload.Info.Total
	// A total at or below the highest so far is no new spend.
	if read.hasTotal && cur.Total <= read.last.Total {
		return
	}
	delta := cur
	if read.hasTotal {
		prev := read.last
		delta = codexUsage{In: cur.In - prev.In, Cached: cur.Cached - prev.Cached, CacheWrite: cur.CacheWrite - prev.CacheWrite, Out: cur.Out - prev.Out}
	}
	read.last, read.hasTotal = cur, true
	if tc.Timestamp.Before(since) {
		return // the baseline, not counted
	}
	var prompt int64
	if last := tc.Payload.Info.Last; last != nil {
		prompt = last.In
	}
	read.events = append(read.events, event{at: tc.Timestamp, model: read.model, prompt: prompt, Counts: Counts{In: delta.In - delta.Cached, CacheRead: delta.Cached, CacheWrite: delta.CacheWrite, Out: delta.Out}})
	window.include(tc.Timestamp)
}

// rolloutMeta finds the session_meta among the rollout's first lines.
func rolloutMeta(f *os.File, b *budget) (codexMeta, bool) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return codexMeta{}, false
	}
	r := b.header(f)
	for k := 0; k < metaLines; k++ {
		line, err := readLine(r, b)
		if line != nil {
			var m codexMeta
			if json.Unmarshal(line, &m) == nil && m.Type == "session_meta" {
				return m, true
			}
		}
		if err != nil && !errors.Is(err, errLineTooLong) {
			return codexMeta{}, false
		}
	}
	return codexMeta{}, false
}

// noteRateLimits keeps the account facts of the newest event: the latest
// credit balance seen, whether a limit is reached now, and whether the plan
// reports windows at all.
func noteRateLimits(tc codexTokenCount, facts *codexAccount) {
	rl := tc.Payload.RateLimits
	if rl == nil {
		return
	}
	facts.reportSeen = true
	if rl.Credits != nil && rl.Credits.Balance != nil && tc.Timestamp.After(facts.balanceAt) {
		facts.balance, facts.balanceAt = *rl.Credits.Balance, tc.Timestamp
	}
	if notNull(rl.Primary) || notNull(rl.Secondary) {
		facts.windowsSeen = true
	}
	if tc.Timestamp.After(facts.newestAt) {
		facts.newestAt = tc.Timestamp
		facts.reached = ""
		if rl.ReachedType != nil {
			facts.reached = *rl.ReachedType
		}
	}
}

func notNull(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}
