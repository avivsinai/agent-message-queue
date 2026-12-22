package usage

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

type historyDecoder struct{}

// NewHistoryDecoder binds history collection to the same decoders used by
// the live usage readers. It does not establish a second reader.
func NewHistoryDecoder() edge.HistoryDecoder { return historyDecoder{} }

// HistoryReadsHarness reports whether compact history records decode this
// harness. It is the single capability check for consumers that must not
// mistake a mapped but unread conversation for idle work.
func HistoryReadsHarness(harness string) bool {
	switch harness {
	case Claude, Pi:
		return true
	default:
		return false
	}
}

func historyCounts(in Counts) edge.HistoryCounts {
	return edge.HistoryCounts{In: in.In, Out: in.Out, CacheRead: in.CacheRead, CacheWrite: in.CacheWrite, CacheWrite1h: in.CacheWrite1h,
		Cost: in.Cost, CostKind: in.CostKind}
}

func (historyDecoder) Fingerprint(harness string) string {
	switch harness {
	case Claude:
		return fmt.Sprintf("claude|history-v3|workflow-subagents|version-range=%d.%d.%d..%d.%d.%d",
			claudeVersions.min[0], claudeVersions.min[1], claudeVersions.min[2], claudeVersions.below[0], claudeVersions.below[1], claudeVersions.below[2])
	case Pi:
		return "pi|history-v2|format=" + strconv.Itoa(piFormat)
	default:
		return harness + "|history-v2|model-v1"
	}
}

func (historyDecoder) Paths(harness, home string, wall time.Duration) ([]string, bool) {
	b := &budget{deadline: time.Now().Add(wall), bytes: math.MaxInt64, clock: time.Now}
	// Discovery must name the same canonical files that the safe open checks.
	// A configured home alias is resolved once; symlink/path ownership checks
	// on every discovered file remain unchanged.
	files, incomplete := sessionFiles(harness, CanonicalHome(home), time.Time{}, func(string) bool { return false }, b)
	out := make([]string, len(files))
	for i, file := range files {
		out[i] = file.path
	}
	return out, incomplete
}

func (historyDecoder) Open(path string) (*os.File, os.FileInfo, string) {
	return openRecordedSessionFile(path)
}

func (historyDecoder) ClaudeCwd(raw []byte) (string, bool) { return claudeCwd(raw) }

func (historyDecoder) DecodeClaude(raw []byte) (edge.HistoryLine, bool) {
	fact, _ := parseClaudeFact(raw, time.Time{})
	if fact.message == "" && !fact.unsupportedUsage {
		return edge.HistoryLine{}, false
	}
	id := fact.message
	if id == "" {
		id = fact.response
	}
	return edge.HistoryLine{ID: id, Request: fact.request, Session: fact.id,
		At: fact.spend.at, Model: baseModelID(fact.spend.model, false), Counts: historyCounts(fact.spend.Counts),
		UnknownVersion: fact.unsupportedUsage}, true
}

func (historyDecoder) DecodePi(raw []byte, provider string) (edge.HistoryLine, string, bool) {
	id, count, ok := parsePiUsage(raw, time.Time{}, provider)
	if !ok {
		return edge.HistoryLine{}, provider, false
	}
	provider = count.identity.provider
	return edge.HistoryLine{ID: id, At: count.ev.at, Model: baseModelID(count.ev.model, true), Counts: historyCounts(count.ev.Counts)}, provider, true
}

func (historyDecoder) DecodePiSession(raw []byte) (edge.HistorySession, bool) {
	var h piHeader
	if json.Unmarshal(raw, &h) != nil || h.Type != "session" || h.ID == "" || h.Cwd == "" {
		return edge.HistorySession{}, false
	}
	return edge.HistorySession{ID: h.ID, Cwd: h.Cwd, Parent: h.ParentSession, Verified: string(h.Version) == strconv.Itoa(piFormat)}, true
}
