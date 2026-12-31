package usagecache

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/usage"
)

// Names shared with the plan-limit projection.
const (
	// The cross-slice provider value remains a literal here until the shared
	// constant lands; this slice does not own that declaration.
	claudeProvider         = "claude"
	statuslineSource       = "claude-statusline"
	statuslineContract     = "claude-code/statusline/v1"
	statuslineFactFile     = "claude-statusline-v1.json"
	maxClaudeStatuslineIn  = 1 << 20
	statuslineStaleAfter   = 15 * time.Minute
	statuslineRefreshAfter = 5 * time.Minute
)

type statuslineFileV1 struct {
	Schema int                        `json:"schema"`
	Homes  map[string]statuslineEntry `json:"homes"`
}

type statuslineEntry struct {
	ObservedAt     time.Time         `json:"observed_at"`
	TranscriptPath string            `json:"transcript_path"`
	Source         string            `json:"source,omitempty"`
	FiveHour       *statuslineWindow `json:"five_hour,omitempty"`
	SevenDay       *statuslineWindow `json:"seven_day,omitempty"`
}

type statuslineWindow struct {
	UsedPercent float64    `json:"used_percent"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	ObservedAt  time.Time  `json:"observed_at,omitempty"`
	Source      string     `json:"source,omitempty"`
}

// statuslineInput mirrors only the documented Claude fields persisted by
// the relay. No session text or account identity is persisted.
type statuslineInput struct {
	TranscriptPath string `json:"transcript_path"`
	RateLimits     *struct {
		FiveHour *statuslineWindowInput `json:"five_hour"`
		SevenDay *statuslineWindowInput `json:"seven_day"`
	} `json:"rate_limits"`
}

type statuslineWindowInput struct {
	UsedPercent *float64 `json:"used_percentage"`
	ResetsAt    *int64   `json:"resets_at"`
}

// RecordClaudeStatusline persists one Claude status-line reading through
// the AMQ user home. Input and storage errors require no status-line UI.
func RecordClaudeStatusline(data []byte) error {
	if len(data) > maxClaudeStatuslineIn {
		return nil
	}
	var in statuslineInput
	if json.Unmarshal(data, &in) != nil {
		return nil
	}
	home, ok := claudeHomeFromTranscript(in.TranscriptPath)
	if !ok || in.RateLimits == nil {
		return nil
	}
	root, err := amqhome.EnsureDir()
	if err != nil {
		return err
	}
	return recordClaudeStatuslineReading(in, home, time.Now(), root)
}

func recordClaudeStatuslineAt(data []byte, now time.Time, root string) error {
	if len(data) > maxClaudeStatuslineIn {
		return nil
	}
	var in statuslineInput
	if json.Unmarshal(data, &in) != nil {
		return nil
	}
	home, ok := claudeHomeFromTranscript(in.TranscriptPath)
	if !ok || in.RateLimits == nil {
		return nil
	}
	return recordClaudeStatuslineReading(in, home, now, root)
}

func recordClaudeStatuslineReading(in statuslineInput, home string, now time.Time, root string) error {
	e, ok := statuslineReading(in, home, now)
	if !ok {
		return nil
	}
	return recordClaudeEntry(e, home, now, root, false)
}

func recordClaudeEntry(e statuslineEntry, home string, now time.Time, root string, keepMissingWindows bool) error {
	e.FiveHour = withStatuslineWindowObservation(e.FiveHour, e.ObservedAt, e.source())
	e.SevenDay = withStatuslineWindowObservation(e.SevenDay, e.ObservedAt, e.source())
	path := filepath.Join(root, "usage", statuslineFactFile)
	previous, found, readErr := readStatuslineFile(path)
	if errors.Is(readErr, errCorruptStatusline) {
		previous = statuslineFileV1{}
	} else if readErr != nil {
		return readErr
	}
	previousEntry, exists := previous.Homes[home]
	if exists && previousEntry.ObservedAt.After(e.ObservedAt) {
		return nil
	}
	if exists && keepMissingWindows {
		e.TranscriptPath = previousEntry.TranscriptPath
		if e.FiveHour == nil {
			e.FiveHour = withStatuslineWindowObservation(previousEntry.FiveHour, previousEntry.ObservedAt, previousEntry.source())
		}
		if e.SevenDay == nil {
			e.SevenDay = withStatuslineWindowObservation(previousEntry.SevenDay, previousEntry.ObservedAt, previousEntry.source())
		}
	}
	if exists && entriesEqualValues(previousEntry, e) && now.Sub(previousEntry.ObservedAt) < statuslineRefreshAfter {
		// Equal values need no write inside the refresh interval. A later
		// equal reading confirms liveness and receives a fresh timestamp.
		e.ObservedAt = previousEntry.ObservedAt
	}
	if found && previous.Equal(home, e) {
		return nil
	}
	old := previous
	if old.Homes == nil {
		old.Homes = make(map[string]statuslineEntry)
	}
	if !statuslineEntryEmpty(e) {
		old.Homes[home] = e
	}
	old.Schema = 1
	data, err := json.MarshalIndent(old, "", "  ")
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(root, filepath.Join("usage", statuslineFactFile), append(data, '\n'), 0o600)
	return err
}

func statuslineReading(in statuslineInput, home string, now time.Time) (statuslineEntry, bool) {
	observed := now.UTC().Truncate(time.Second)
	// Fractional-second input epochs are before this instant, while
	// truncated integer reset times still survive until that second passes.
	reference := observed.Add(-time.Nanosecond)
	var reading statuslineEntry
	reading.TranscriptPath = canonicalTranscriptPath(in.TranscriptPath, home)
	reading.FiveHour = currentStatuslineWindow(in.RateLimits.FiveHour, reference)
	reading.SevenDay = currentStatuslineWindow(in.RateLimits.SevenDay, reference)
	if reading.FiveHour == nil && reading.SevenDay == nil {
		return statuslineEntry{}, false
	}
	reading.ObservedAt = observed
	reading.Source = statuslineSource
	return reading, true
}

func currentStatuslineWindow(w *statuslineWindowInput, now time.Time) *statuslineWindow {
	if w == nil {
		return nil
	}
	p, ok := statuslinePercent(w.UsedPercent)
	if !ok {
		return nil
	}
	out := &statuslineWindow{UsedPercent: p}
	if w.ResetsAt != nil {
		t := statuslineTime(*w.ResetsAt)
		if t.Before(now) {
			return nil
		}
		out.ResetsAt = &t
	}
	return out
}

func statuslinePercent(p *float64) (float64, bool) {
	if p == nil || math.IsNaN(*p) || math.IsInf(*p, 0) || *p < 0 || *p > 100 {
		return 0, false
	}
	return *p, true
}

func statuslineTime(seconds int64) time.Time {
	return time.Unix(seconds, 0).UTC()
}

// claudeHomeFromTranscript uses the one documented local path relationship:
// <home>/projects/<slug>/<transcript>.jsonl. It never locates a home from
// HOME, a configured harness setting or shared process state.
func claudeHomeFromTranscript(path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	dir, file := filepath.Split(filepath.Clean(path))
	if filepath.Ext(file) != ".jsonl" || file == ".jsonl" {
		return "", false
	}
	projects, slug := filepath.Split(filepath.Clean(dir))
	if slug == "" || slug == "projects" || filepath.Base(filepath.Clean(projects)) != "projects" {
		return "", false
	}
	home := filepath.Dir(filepath.Clean(projects))
	if home == string(filepath.Separator) || home == "." || home == filepath.Clean(projects) {
		return "", false
	}
	canonical, err := filepath.EvalSymlinks(home)
	if err != nil {
		return "", false
	}
	canonical, err = filepath.Abs(canonical)
	return canonical, err == nil
}

func canonicalTranscriptPath(path, home string) string {
	dir, file := filepath.Split(filepath.Clean(path))
	_, slug := filepath.Split(filepath.Clean(dir))
	return filepath.Join(home, "projects", slug, file)
}

func (f statuslineFileV1) Equal(home string, wanted statuslineEntry) bool {
	got, ok := f.Homes[home]
	return ok && entriesEqual(got, wanted)
}

func withStatuslineWindowObservation(w *statuslineWindow, observed time.Time, source string) *statuslineWindow {
	if w == nil {
		return nil
	}
	out := *w
	if out.ObservedAt.IsZero() {
		out.ObservedAt = observed
	}
	if out.Source == "" {
		out.Source = source
	}
	return &out
}

func statuslineEntryEmpty(e statuslineEntry) bool {
	return e.ObservedAt.IsZero() && e.TranscriptPath == "" && e.FiveHour == nil && e.SevenDay == nil
}

func entriesEqual(a, b statuslineEntry) bool {
	return a.ObservedAt.Equal(b.ObservedAt) && entriesEqualValues(a, b)
}

func entriesEqualValues(a, b statuslineEntry) bool {
	return a.TranscriptPath == b.TranscriptPath && a.source() == b.source() && windowsEqual(a.FiveHour, b.FiveHour) && windowsEqual(a.SevenDay, b.SevenDay)
}

func (e statuslineEntry) source() string {
	if e.Source == "" {
		return statuslineSource
	}
	return e.Source
}

func isClaudeQuotaSource(source string) bool {
	return source == statuslineSource || source == claudeStreamSource
}

func windowsEqual(a, b *statuslineWindow) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.UsedPercent != b.UsedPercent || (a.ResetsAt == nil) != (b.ResetsAt == nil) {
		return false
	}
	return a.ResetsAt == nil || a.ResetsAt.Equal(*b.ResetsAt)
}

var errCorruptStatusline = errors.New("invalid Claude status-line cache")

func readStatuslineFile(path string) (statuslineFileV1, bool, error) {
	data, err := fsq.ReadRegularNoFollowBounded(path, maxFile)
	if errors.Is(err, os.ErrNotExist) {
		return statuslineFileV1{Schema: 1, Homes: make(map[string]statuslineEntry)}, false, nil
	}
	if err != nil {
		return statuslineFileV1{}, false, err
	}
	var f statuslineFileV1
	if json.Unmarshal(data, &f) != nil || f.Schema != 1 {
		return statuslineFileV1{}, true, errCorruptStatusline
	}
	return f, true, nil
}

// usageResultWithoutStatusline keeps Claude identity facts while removing
// the independent status-line facts merged by LoadFacts.
func usageResultWithoutStatusline(r usage.Result) usage.Result {
	out := usage.Result{Buckets: r.Buckets, Identities: r.Identities}
	out.Windows = withoutStatusline(r.Windows)
	out.Money = withoutStatusline(r.Money)
	out.Failures = withoutStatuslineFailures(r.Failures)
	return out
}

func withoutStatuslineFailures(in []usage.Fact[usage.Failure]) []usage.Fact[usage.Failure] {
	var out []usage.Fact[usage.Failure]
	for _, f := range in {
		isReadFailure := f.Account.Provider == claudeProvider && f.Account.Home == "" && f.Evidence.Source == statuslineSource && f.Value.Code == usage.FailCacheRead
		if !isReadFailure {
			out = append(out, f)
		}
	}
	return out
}

func withoutStatusline[T any](in []usage.Fact[T]) []usage.Fact[T] {
	var out []usage.Fact[T]
	for _, f := range in {
		if !isClaudeQuotaSource(f.Evidence.Source) && (f.Account.Provider != "" || f.Evidence.Source != "") {
			out = append(out, f)
		}
	}
	return out
}

func (s Store) loadStatuslineFacts(now time.Time) usage.Result {
	f, _, err := readStatuslineFile(filepath.Join(s.dir, statuslineFactFile))
	if err != nil {
		return usage.Result{Failures: []usage.Fact[usage.Failure]{{Account: usage.Account{Provider: claudeProvider}, Value: usage.Failure{Code: usage.FailCacheRead, Detail: statuslineFactFile + " unreadable"}, Evidence: usage.Evidence{Source: statuslineSource, Contract: statuslineContract, ObservedAt: now}}}}
	}
	homes := make([]string, 0, len(f.Homes))
	for home := range f.Homes {
		homes = append(homes, home)
	}
	sort.Strings(homes)
	var out usage.Result
	for _, home := range homes {
		entry := f.Homes[home]
		// Each explicit reset governs its own validity. A no-reset reading
		// expires when its observation passes the board's age bound.
		windowObservation := func(w *statuslineWindow) (time.Time, string) {
			observed, source := entry.ObservedAt, entry.source()
			if w != nil {
				if !w.ObservedAt.IsZero() {
					observed = w.ObservedAt
				}
				if w.Source != "" {
					source = w.Source
				}
			}
			return observed, source
		}
		windowCurrent := func(w *statuslineWindow) bool {
			observed, _ := windowObservation(w)
			return w != nil && ((w.ResetsAt != nil && now.Before(*w.ResetsAt)) || (w.ResetsAt == nil && now.Sub(observed) <= statuslineStaleAfter))
		}
		acct := usage.Account{Provider: claudeProvider, Home: home, TranscriptPath: entry.TranscriptPath}
		appendWindow := func(w *statuslineWindow, slot, kind string, minutes int64) {
			if !windowCurrent(w) {
				return
			}
			observed, source := windowObservation(w)
			contract := statuslineContract
			if source == claudeStreamSource {
				contract = claudeStreamContract
			}
			ev := usage.Evidence{Source: source, Contract: contract, ObservedAt: observed}
			out.Windows = appendCurrentStatuslineWindow(out.Windows, acct, ev, w, slot, kind, minutes, now)
		}
		appendWindow(entry.FiveHour, "five_hour", usage.Window5h, 300)
		appendWindow(entry.SevenDay, "seven_day", usage.WindowWeekly, 10080)
	}
	return out
}

func appendCurrentStatuslineWindow(out []usage.Fact[usage.Window], acct usage.Account, ev usage.Evidence, w *statuslineWindow, slot, kind string, minutes int64, now time.Time) []usage.Fact[usage.Window] {
	if w == nil || w.ResetsAt != nil && !now.Before(*w.ResetsAt) {
		return out
	}
	v := usage.Window{LimitID: claudeProvider, Slot: slot, Reported: usage.Present, Kind: kind,
		DurationMinutes: usage.Some(minutes), UsedPercent: usage.Some(w.UsedPercent)}
	if w.ResetsAt != nil {
		v.ResetsAt = usage.Some(*w.ResetsAt)
	}
	return append(out, usage.Fact[usage.Window]{Account: acct, Value: v, Evidence: ev})
}
