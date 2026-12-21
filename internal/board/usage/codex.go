package usage

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/avivsinai/agent-message-queue/usage"
)

// CodexNoRateLimitReport is the diagnostic for a rollout with no rate limit report.
const CodexNoRateLimitReport = "limit unknown (no rate limit report read)"

// codexMeta is the rollout's session_meta: the thread id, its working
// directory, and the parent thread of a spawned subagent.
type codexMeta struct {
	Type    string `json:"type"`
	Payload struct {
		ID               string          `json:"id"`
		Cwd              string          `json:"cwd"`
		ForkedFrom       string          `json:"forked_from_id"`
		CLIVersion       string          `json:"cli_version"`
		Source           json.RawMessage `json:"source"`
		CreatorAccountID string          `json:"creator_account_id"`
		ModelProvider    string          `json:"model_provider"`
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
	Reasoning  int64 `json:"reasoning_output_tokens"`
}

// codexTokenCount is one token_count event. total_token_usage is the
// thread's cumulative count; consecutive events can repeat it or report an
// older, lower total, so spend is the rise above the highest total so far,
// never a sum of last_token_usage.
type codexTokenCount struct {
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		Type   string `json:"type"`
		TurnID string `json:"turn_id"`
		Info   *struct {
			Total *codexUsage `json:"total_token_usage"`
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
		Model  string `json:"model"`
		TurnID string `json:"turn_id"`
	} `json:"payload"`
}

var codexKeys = [][]byte{[]byte(`"token_count"`), []byte(`"turn_context"`), []byte(`"token_usage_record"`)}

// The request ledger carries the provider's per-response counters.
type codexRequest struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		Thread   string      `json:"thread_id"`
		Response string      `json:"response_id"`
		Turn     string      `json:"turn_id"`
		Model    string      `json:"model"`
		Usage    *codexUsage `json:"usage"`
	} `json:"payload"`
}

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
	acct.LimitObservations = []LimitObservation{}
	since := now.Add(-span)
	threads := map[string]*Session{}
	parents := map[string]string{}
	child := map[string]bool{}
	var facts codexAccount
	var rollouts []codexFile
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
		acct.LimitObservations = append(acct.LimitObservations, read.limitObservations...)
		if read.id == "" {
			continue
		}
		rollouts = append(rollouts, read)
		s := threads[read.id]
		if s == nil {
			s = &Session{Harness: Codex, ID: read.id, FilePath: fl.path}
			threads[read.id] = s
		}
		if read.unknown != "" {
			s.Unknown = read.unknown
		}
		if !child[read.id] {
			s.prompts = append(s.prompts, read.prompts...)
		}
	}
	threadAttrs := sessionAttributions{}
	reconcileCodex(rollouts, threads, since, threadAttrs)
	// A child thread's spend rolls up to its root through recorded parents;
	// a parent outside the read set still collects it under its own id.
	roots := map[string]*Session{}
	rootAttrs := sessionAttributions{}
	for _, id := range slices.Sorted(maps.Keys(threads)) {
		s := threads[id]
		if !s.Counted() && !s.HasPrompts() && s.Unknown == "" {
			continue
		}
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
		for _, event := range s.events {
			event.nonNative = id != root
			r.events = append(r.events, event)
		}
		if !child[id] {
			r.prompts = append(r.prompts, s.prompts...)
		}
		if r.Unknown == "" {
			r.Unknown = s.Unknown
		}
		to := rootAttrs.session(root)
		if from := threadAttrs[id]; from != nil {
			to.events = append(to.events, from.events...)
		}
		if id == root {
			to.filePath = s.FilePath
		}
	}
	acct.Sessions = identifySessions(acct.Home, sortedSessions(roots), rootAttrs)
	if facts.reached != "" {
		acct.Limits = append(acct.Limits, Limit{Kind: "reached", Name: facts.reached, AsOf: facts.newestAt, Source: "rollout"})
	}
	if facts.balance != "" {
		acct.Limits = append(acct.Limits, Limit{Kind: "credits", Name: "credits", Balance: facts.balance, AsOf: facts.balanceAt, Source: "rollout"})
	}
	acct.LimitObservations = newestLimitObservations(acct.LimitObservations)
	var reason string
	switch {
	case facts.unknown != "":
		reason = SessionFormatUnknown
	case facts.windowsSeen:
		reason = "plan windows reported; this version does not read them"
	case facts.reportSeen:
		reason = "windows not reported by this plan"
	default:
		reason = CodexNoRateLimitReport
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
	provider, remote             string
	outcome                      readOutcome
	skipped                      int
	samples                      []codexSample
	fork, turn                   string
	fromStart                    bool
	prompts                      []prompt
	account                      codexAccount
	limitObservations            []LimitObservation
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
	read.id, read.version, read.fork = meta.Payload.ID, meta.Payload.CLIVersion, meta.Payload.ForkedFrom
	read.provider = strings.ToLower(meta.Payload.ModelProvider)
	if read.provider == "" {
		read.provider = "openai"
	}
	if meta.Payload.CreatorAccountID != "" {
		read.remote = usage.RemoteKey(usage.ProviderCodex, meta.Payload.CreatorAccountID)
	}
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
		previous.facts.version == read.version && previous.facts.parent == read.parent && previous.facts.fork == read.fork {
		scanFrom = data.resumeFrom(f, previous, b)
		read.samples, read.prompts = slices.Clip(read.samples), slices.Clip(read.prompts)
	}
	var intern stringInterner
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
				read.turn = intern.intern(turn.Payload.TurnID)
				if turn.Payload.Model != "" {
					read.model = intern.intern(turn.Payload.Model)
				}
				return true
			}
			if bytes.Contains(raw, codexKeys[2]) {
				var req codexRequest
				if json.Unmarshal(raw, &req) == nil && req.Type == "token_usage_record" {
					r := req.Payload
					if r.Thread != "" && r.Response != "" && r.Usage != nil {
						model := r.Model
						if model == "" {
							model = read.model
						}
						c := r.Usage.counts()
						read.samples = append(read.samples, codexSample{
							model:    intern.intern(model),
							owner:    intern.intern(r.Thread),
							response: r.Response,
							turn:     intern.intern(r.Turn),
							at:       req.Timestamp.UnixNano(),
							prompt:   r.Usage.In,
							counts:   [4]int64{c.In, c.CacheRead, c.CacheWrite, c.Out},
						})
						if !req.Timestamp.Before(since) {
							data.window.include(req.Timestamp)
						}
					}
					return true
				}
			}
			var tc codexTokenCount
			if json.Unmarshal(raw, &tc) != nil || tc.Payload.Type != "token_count" {
				return true
			}
			noteRateLimits(tc, &read.account)
			read.noteLimitObservation(tc)
			if tc.Payload.Info == nil || tc.Payload.Info.Total == nil {
				return true
			}
			if !read.hasTotal && !tc.Timestamp.Before(since) && off > 0 {
				baselineMissing = true
				data.window.include(tc.Timestamp)
				return false
			}
			read.count(tc, since, &data.window, &intern)
			return true
		})
		if baselineMissing {
			off = max(0, off-backStep)
			scanFrom = off
			read.samples, read.prompts, read.limitObservations, read.hasTotal, read.model, read.turn = nil, nil, nil, false, "", ""
			continue
		}
		read.fromStart = off == 0
		read.samples = shrinkSlice(read.samples)
		read.prompts = shrinkSlice(read.prompts)
		// Checkpointed per-file evidence is bounded independently of the
		// report count; resumptions merge later observations into it.
		read.limitObservations = newestLimitObservations(read.limitObservations)
		read.outcome = readIncomplete
		if end.done {
			read.outcome = readDone
		}
		// A growing file can resume only if it never needed to back up
		// for a baseline. On a rewind, the earlier attempts contribute
		// to the read budget and belong to this seek result.
		data.finish(f, end, caching && off == data.start)
		data.prefixBytes = before - b.bytes + scanFrom - off
		return data
	}
}

func (read *codexFile) count(tc codexTokenCount, since time.Time, window *readWindow, intern *stringInterner) {
	cur := *tc.Payload.Info.Total
	if read.hasTotal && cur.Total <= read.last.Total {
		return
	}
	delta := cur.minus(read.last)
	read.last, read.hasTotal = cur, true
	var last codexUsage
	if tc.Payload.Info.Last != nil {
		last = *tc.Payload.Info.Last
	}
	c := delta.counts()
	var incIn int64
	if delta.In != last.In {
		incIn = delta.In
	}
	turn := tc.Payload.TurnID
	if turn == "" {
		turn = read.turn
	}
	read.samples = append(read.samples, codexSample{
		model:          intern.intern(read.model),
		turn:           intern.intern(turn),
		at:             tc.Timestamp.UnixNano(),
		prompt:         last.In,
		incrementInput: incIn,
		counts:         [4]int64{c.In, c.CacheRead, c.CacheWrite, c.Out},
		legacy:         &codexLegacy{total: cur, last: last},
	})
	if !tc.Timestamp.Before(since) {
		window.include(tc.Timestamp)
	}
}

type codexLegacy struct {
	total, last codexUsage
}

// A sample is either an identified API response or an increase in the
// legacy thread counters. The raw evidence survives an append checkpoint.
type codexSample struct {
	model, owner, response, turn string
	at                           int64
	prompt, incrementInput       int64
	counts                       [4]int64 // In, CacheRead, CacheWrite, Out
	legacy                       *codexLegacy
}

func (s codexSample) toEvent() event {
	return event{
		at:             time.Unix(0, s.at).UTC(),
		model:          s.model,
		prompt:         s.prompt,
		incrementInput: s.incrementInput,
		Counts: Counts{
			In:                   s.counts[0],
			CacheRead:            s.counts[1],
			CacheWrite:           s.counts[2],
			CacheWriteUnknownTTL: max(0, s.counts[2]),
			Out:                  s.counts[3],
		},
	}
}

func (r codexFile) cacheBytes() int64 {
	n := int64(cap(r.samples))*int64(unsafe.Sizeof(codexSample{})) +
		int64(cap(r.prompts))*int64(unsafe.Sizeof(prompt{}))
	for _, s := range r.samples {
		n += int64(len(s.response))
		if s.legacy != nil {
			n += int64(unsafe.Sizeof(codexLegacy{}))
		}
	}
	return n
}

func (u codexUsage) counts() Counts {
	return Counts{In: u.In - u.Cached, CacheRead: u.Cached, CacheWrite: u.CacheWrite, CacheWriteUnknownTTL: max(0, u.CacheWrite), Out: u.Out}
}

func (u codexUsage) minus(prev codexUsage) codexUsage {
	return codexUsage{
		In: u.In - prev.In, Cached: u.Cached - prev.Cached, CacheWrite: u.CacheWrite - prev.CacheWrite,
		Out: u.Out - prev.Out, Total: u.Total - prev.Total, Reasoning: u.Reasoning - prev.Reasoning,
	}
}

// A legacy increase is identified by its counters and the chain of increases
// before it in a rollout read from its start.
type codexStep struct {
	first              *codexSample
	mirrored           bool
	next               *codexStep
	diverged, complete bool
}

type codexEdge struct {
	previous    *codexStep
	total, last codexUsage
	turn        string
}

type codexRequestID struct{ thread, response string }

type codexHistory struct {
	roots    map[string]*codexStep
	edges    map[codexEdge]*codexStep
	requests map[codexRequestID]*codexSample
}

func reconcileCodex(files []codexFile, threads map[string]*Session, since time.Time, attr sessionAttributions) {
	h := codexHistory{map[string]*codexStep{}, map[codexEdge]*codexStep{}, map[codexRequestID]*codexSample{}}
	starts := make([]*codexStep, len(files))
	for i, f := range files {
		start := &codexStep{}
		if f.fromStart {
			if root := h.roots[f.id]; root != nil {
				start = root
			} else {
				h.roots[f.id] = start
			}
		}
		starts[i] = start
		h.index(f, start)
	}
	for i, f := range files {
		if len(f.samples) != 0 {
			h.collect(f, starts[i], threads[f.id], since, attr.session(f.id))
		}
	}
}

// Index all files before emitting spend: a legacy-only copy can be listed
// before the copy that carries the identified response and its mirror.
func (h *codexHistory) index(f codexFile, step *codexStep) {
	requestTurns := map[string]bool{}
	for i := range f.samples {
		row := &f.samples[i]
		if row.response == "" {
			continue
		}
		if row.turn != "" {
			requestTurns[row.turn] = true
		}
		key := codexRequestID{row.owner, row.response}
		if old := h.requests[key]; row.owner == f.id && (old == nil || row.at < old.at) {
			h.requests[key] = row
		}
	}
	for i := range f.samples {
		row := &f.samples[i]
		if row.response != "" {
			continue
		}
		edge := codexEdge{step, row.legacy.total, row.legacy.last, row.turn}
		next := h.edges[edge]
		if next == nil {
			next = &codexStep{}
			h.edges[edge] = next
		}
		if step.next == nil {
			step.next = next
		} else if step.next != next {
			step.diverged = true
		}
		if next.first == nil || row.at < next.first.at {
			next.first = row
		}
		next.mirrored = next.mirrored || requestTurns[row.turn]
		step = next
	}
	if f.outcome == readDone {
		step.complete = true
	}
}

func (h *codexHistory) collect(f codexFile, step *codexStep, session *Session, since time.Time, attrs *sessionAttribution) {
	parent := h.roots[f.fork]
	if !f.fromStart {
		parent = nil
	}
	unresolved := f.fork != ""
	conflicting := false
	for i := range f.samples {
		row := &f.samples[i]
		ev := row.toEvent()
		if row.response != "" {
			if h.requests[codexRequestID{row.owner, row.response}] != row {
				continue
			}
		} else {
			conflicting = conflicting || step.diverged
			step = h.edges[codexEdge{step, row.legacy.total, row.legacy.last, row.turn}]
			if parent != nil {
				next := h.edges[codexEdge{parent, row.legacy.total, row.legacy.last, row.turn}]
				// After a verified shared prefix, a divergence is local
				// when the parent's next step or its end was actually read.
				unresolved = parent.first == nil || parent.next == nil && !parent.complete
				parent = next
				if parent != nil {
					continue
				}
			}
			if step.first != row || step.mirrored {
				continue
			}
			if unresolved || conflicting {
				ev.Unpriced = ev.Fresh() + ev.CacheRead
			}
		}
		if !ev.at.Before(since) {
			session.events = append(session.events, ev)
			id := sessionIdentity{provider: f.provider, remoteKey: f.remote}
			attrs.events = append(attrs.events, id)
		}
	}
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

func (read *codexFile) noteLimitObservation(tc codexTokenCount) {
	rl := tc.Payload.RateLimits
	if rl == nil {
		return
	}
	observation := func(limit Limit, cleared bool) {
		provider := read.provider
		if provider == "" {
			provider = Codex
		}
		read.limitObservations = append(read.limitObservations,
			LimitObservation{Provider: provider, RemoteKey: read.remote, Limit: limit, Cleared: cleared})
	}
	limit := Limit{Kind: "reached", AsOf: tc.Timestamp, Source: "rollout"}
	cleared := true
	if rl.ReachedType != nil && *rl.ReachedType != "" {
		limit.Name = *rl.ReachedType
		cleared = false
	}
	observation(limit, cleared)
	if rl.Credits != nil && rl.Credits.Balance != nil {
		provider := read.provider
		if provider == "" {
			provider = Codex
		}
		read.limitObservations = append(read.limitObservations,
			LimitObservation{Provider: provider, RemoteKey: read.remote,
				Limit: Limit{Kind: "credits", Name: "credits", Balance: *rl.Credits.Balance, AsOf: tc.Timestamp, Source: "rollout"}})
	}
	reason := "windows not reported by this plan"
	if notNull(rl.Primary) || notNull(rl.Secondary) {
		reason = "plan windows reported; this version does not read them"
	}
	observation(Limit{Kind: "unknown", Name: "windows", Source: "rollout", Reason: reason, AsOf: tc.Timestamp}, false)
}

func notNull(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}
