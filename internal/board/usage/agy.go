package usage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"
)

const agyNoLimits = "limit unknown (agy records no plan limits)"

// agyLine is the subset of an agy transcript.jsonl row kept for model
// observations, token counts, and turn attribution. No transcript prose is
// retained beyond classifying USER_INPUT prompts.
type agyLine struct {
	StepIndex       int       `json:"step_index"`
	Source          string    `json:"source"`
	Type            string    `json:"type"`
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
	Model           string    `json:"model"`
	InputTokens     int64     `json:"input_tokens"`
	CacheReadTokens int64     `json:"cache_read_tokens"`
	OutputTokens    int64     `json:"output_tokens"`
	Content         string    `json:"content"`
}

var (
	agyPlannerKey = []byte(`"PLANNER_RESPONSE"`)
	agyUserKey    = []byte(`"USER_INPUT"`)
	agyScanKeys   = [][]byte{agyPlannerKey, agyUserKey}
)

type agyFileCount struct {
	step   int
	model  string
	at     int64
	counts [3]int64 // In, CacheRead, Out
}

func (c agyFileCount) toEvent() event {
	return event{
		at:    time.Unix(0, c.at).UTC(),
		model: c.model,
		Counts: Counts{
			In:        c.counts[0],
			CacheRead: c.counts[1],
			Out:       c.counts[2],
		},
	}
}

type agyFileRead struct {
	id      string
	outcome readOutcome
	skipped int
	counts  []agyFileCount
	prompts []prompt
}

func (r agyFileRead) cacheBytes() int64 {
	return int64(cap(r.counts))*int64(unsafe.Sizeof(agyFileCount{})) +
		int64(cap(r.prompts))*int64(unsafe.Sizeof(prompt{}))
}

// readAgy reads agy brain transcripts that are structurally bound to a seat of
// this fleet (via mapping or a seat-recorded SessionFile). Because agy's
// transcript.jsonl carries no working directory field, unmapped conversations
// from other projects are skipped without scanning or guessing project
// membership.
func readAgy(acct *Account, files []file, now time.Time, mapping Mapping, b *budget, cache map[string]transcript[agyFileRead]) {
	since := now.Add(-span)
	sessions := map[string]*Session{}
	attrs := sessionAttributions{}
	seenSteps := map[string]map[int]bool{}
	alwaysEligible := func(string) bool { return true }

	for i := range files {
		if b.spent() {
			break
		}
		fl := &files[i]
		convID := sessionFileID(Agy, fl.path)
		if convID == "" {
			continue
		}
		if !fl.recorded && !mappedPath(Agy, fl.path, mapping) {
			acct.Read++
			continue
		}
		data := loadTranscript(cache, fl.path, since, alwaysEligible, b, fl.open, func(f *os.File, previous *transcript[agyFileRead]) transcript[agyFileRead] {
			return readAgySession(f, convID, since, b, previous, cache != nil)
		})
		read := data.facts
		acct.Skipped += read.skipped
		if read.outcome == readDone {
			acct.Read++
		}
		if len(read.counts) == 0 && len(read.prompts) == 0 {
			continue
		}
		s := sessions[convID]
		if s == nil {
			s = &Session{Harness: Agy, ID: convID}
			sessions[convID] = s
		}
		a := attrs.session(convID)
		if a.filePath == "" {
			a.filePath = filepath.Clean(fl.path)
		}
		steps := seenSteps[convID]
		if steps == nil {
			steps = map[int]bool{}
			seenSteps[convID] = steps
		}
		for _, c := range read.counts {
			if c.step >= 0 && steps[c.step] {
				continue
			}
			if c.step >= 0 {
				steps[c.step] = true
			}
			s.events = append(s.events, c.toEvent())
			a.events = append(a.events, sessionIdentity{provider: Agy})
		}
		if len(read.prompts) > 0 {
			s.prompts = append(s.prompts, read.prompts...)
		}
	}

	acct.Sessions = identifySessions(acct.Home, sortedSessions(sessions), attrs)
	acct.Limits = append(acct.Limits, Limit{Kind: "unknown", Source: "none", Reason: agyNoLimits})
}

func readAgySession(f *os.File, convID string, since time.Time, b *budget, previous *transcript[agyFileRead], caching bool) transcript[agyFileRead] {
	data := transcript[agyFileRead]{window: readWindow{since: since}, inProject: true}
	info, err := f.Stat()
	if err != nil {
		return data
	}
	read := &data.facts
	read.id = convID
	data.start = seekWindow(f, info.Size(), since, b, &data.window)
	off := data.start
	if previous != nil && previous.facts.id == convID {
		off = data.resumeFrom(f, previous, b)
		read.counts = slices.Clip(read.counts)
		read.prompts = slices.Clip(read.prompts)
	}
	var intern stringInterner
	end := scan(f, off, agyScanKeys, b, &read.skipped, func(raw []byte) bool {
		var l agyLine
		if json.Unmarshal(raw, &l) != nil || l.CreatedAt.IsZero() || l.CreatedAt.Before(since) {
			return true
		}
		switch l.Type {
		case "PLANNER_RESPONSE":
			if l.Status != "DONE" {
				return true
			}
			read.counts = append(read.counts, agyFileCount{
				step:   l.StepIndex,
				model:  intern.intern(strings.TrimSpace(l.Model)),
				at:     l.CreatedAt.UnixNano(),
				counts: [3]int64{l.InputTokens, l.CacheReadTokens, l.OutputTokens},
			})
			data.window.include(l.CreatedAt)
		case "USER_INPUT":
			if l.Source != "USER_EXPLICIT" || l.Content == "" {
				return true
			}
			if class, ok := harnessClass(l.Content); ok {
				read.prompts = append(read.prompts, prompt{at: l.CreatedAt, class: class})
				data.window.include(l.CreatedAt)
			}
		}
		return true
	})
	read.counts = shrinkSlice(read.counts)
	read.prompts = shrinkSlice(read.prompts)
	read.outcome = readIncomplete
	if end.done {
		read.outcome = readDone
	}
	data.finish(f, end, caching)
	return data
}
