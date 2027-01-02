package usagecache

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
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
	// NoNumbers holds the valid deliveries without a window, by transcript:
	// sessions of one home can belong to different logins.
	NoNumbers map[string]statuslineEmptyRun `json:"no_numbers,omitempty"`
}

// statuslineEmptyRun is an unbroken run of deliveries without a window.
type statuslineEmptyRun struct {
	Since      time.Time `json:"since"`
	ObservedAt time.Time `json:"observed_at"`
}

type statuslineWindow struct {
	UsedPercent    float64    `json:"used_percent"`
	ResetsAt       *time.Time `json:"resets_at,omitempty"`
	ObservedAt     time.Time  `json:"observed_at,omitempty"`
	Source         string     `json:"source,omitempty"`
	TranscriptPath string     `json:"transcript_path,omitempty"`
}

// statuslineInput mirrors only the documented Claude fields persisted by
// the relay. No session text or account identity is persisted.
type statuslineInput struct {
	TranscriptPath string                     `json:"transcript_path"`
	RateLimits     *statuslineRateLimitsInput `json:"rate_limits"`
	// Only the presence of these two is read, and nothing of them is stored.
	ContextWindow json.RawMessage `json:"context_window"`
	PromptCache   json.RawMessage `json:"prompt_cache"`
}

type statuslineRateLimitsInput struct {
	FiveHour *statuslineWindowInput `json:"five_hour"`
	SevenDay *statuslineWindowInput `json:"seven_day"`
}

type statuslineWindowInput struct {
	UsedPercent *float64 `json:"used_percentage"`
	ResetsAt    *int64   `json:"resets_at"`
}

// RecordClaudeStatusline persists one Claude status-line reading through
// the AMQ user home. Input and storage errors require no status-line UI.
func RecordClaudeStatusline(data []byte) error {
	in, home, ok := claudeStatuslineDelivery(data)
	if !ok {
		return nil
	}
	root, err := amqhome.EnsureDir()
	if err != nil {
		return err
	}
	return recordClaudeStatuslineReading(in, home, time.Now(), root)
}

func recordClaudeStatuslineAt(data []byte, now time.Time, root string) error {
	in, home, ok := claudeStatuslineDelivery(data)
	if !ok {
		return nil
	}
	return recordClaudeStatuslineReading(in, home, now, root)
}

// claudeStatuslineDelivery accepts a status line that can prove what Claude
// reported. Claude omits rate_limits both before the first API response and
// for accounts without limit numbers, so a missing field is an empty delivery
// only after a response; before it, the field is silence.
func claudeStatuslineDelivery(data []byte) (statuslineInput, string, bool) {
	var in statuslineInput
	if len(data) > maxClaudeStatuslineIn || json.Unmarshal(data, &in) != nil {
		return statuslineInput{}, "", false
	}
	home, ok := claudeHomeFromTranscript(in.TranscriptPath)
	if !ok {
		return statuslineInput{}, "", false
	}
	if in.RateLimits == nil {
		if !in.hasAPIResponse() {
			return statuslineInput{}, "", false
		}
		in.RateLimits = &statuslineRateLimitsInput{}
	}
	return in, home, true
}

// hasAPIResponse reads the two fields Claude fills only after the session's
// first API response.
func (in statuslineInput) hasAPIResponse() bool {
	var window struct {
		CurrentUsage json.RawMessage `json:"current_usage"`
	}
	// A context window of another shape proves nothing.
	_ = json.Unmarshal(in.ContextWindow, &window)
	return isJSONObject(window.CurrentUsage) || isJSONObject(in.PromptCache)
}

func isJSONObject(raw json.RawMessage) bool { return len(raw) > 0 && raw[0] == '{' }

func recordClaudeStatuslineReading(in statuslineInput, home string, now time.Time, root string) error {
	e, ok := statuslineReading(in, home, now)
	if !ok {
		return nil
	}
	return recordClaudeEntries(home, root, e)
}

func recordClaudeEntries(home, root string, entries ...statuslineEntry) error {
	path := filepath.Join(root, "usage", statuslineFactFile)
	cache, _, readErr := readStatuslineFile(path)
	if errors.Is(readErr, errCorruptStatusline) {
		cache = statuslineFileV1{}
	} else if readErr != nil {
		return readErr
	}
	old := cache.Homes[home]
	e := old
	for _, reading := range entries {
		e = reading.merge(e)
	}
	if e.FiveHour == old.FiveHour && e.SevenDay == old.SevenDay && maps.Equal(e.NoNumbers, old.NoNumbers) {
		return nil
	}
	if cache.Homes == nil {
		cache.Homes = make(map[string]statuslineEntry)
	}
	cache.Homes[home] = e
	cache.Schema = 1
	data, err := json.MarshalIndent(cache, "", "  ")
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(root, filepath.Join("usage", statuslineFactFile), append(data, '\n'), 0o600)
	return err
}

func (e statuslineEntry) merge(old statuslineEntry) statuslineEntry {
	e.NoNumbers = e.mergeNoNumbers(old.NoNumbers)
	e.FiveHour = e.mergeWindow(old.FiveHour, e.FiveHour)
	e.SevenDay = e.mergeWindow(old.SevenDay, e.SevenDay)
	if e.FiveHour == old.FiveHour && e.SevenDay == old.SevenDay {
		old.NoNumbers = e.NoNumbers
		return old
	}
	// Older readers have one transcript field for both windows. Never give
	// them a common login when the windows came from different sessions.
	if e.FiveHour != nil && e.SevenDay != nil && e.FiveHour.TranscriptPath != e.SevenDay.TranscriptPath {
		e.TranscriptPath = ""
	}
	if old.ObservedAt.After(e.ObservedAt) {
		e.ObservedAt, e.Source = old.ObservedAt, old.source()
	}
	return e
}

// mergeNoNumbers extends or ends the run of e's own transcript. A window ends
// it, and so does a silence longer than the stale bound.
func (e statuslineEntry) mergeNoNumbers(old map[string]statuslineEmptyRun) map[string]statuslineEmptyRun {
	run, known := old[e.TranscriptPath]
	if known && run.ObservedAt.After(e.ObservedAt) {
		return old
	}
	empty := e.FiveHour == nil && e.SevenDay == nil
	if !empty && !known || empty && known && e.ObservedAt.Sub(run.ObservedAt) < statuslineRefreshAfter {
		return old
	}
	out := make(map[string]statuslineEmptyRun, len(old)+1)
	for path, other := range old {
		if e.ObservedAt.Sub(other.ObservedAt) <= statuslineStaleAfter {
			out[path] = other
		}
	}
	if !empty {
		delete(out, e.TranscriptPath)
		return out
	}
	run, live := out[e.TranscriptPath]
	if !live {
		run.Since = e.ObservedAt
	}
	run.ObservedAt = e.ObservedAt
	out[e.TranscriptPath] = run
	return out
}

func statuslineReading(in statuslineInput, home string, now time.Time) (statuslineEntry, bool) {
	observed := now.UTC()
	// Login marks have subsecond precision. Only the reset comparison
	// uses the provider's whole seconds.
	reference := observed.Truncate(time.Second).Add(-time.Nanosecond)
	var reading statuslineEntry
	reading.TranscriptPath = canonicalTranscriptPath(in.TranscriptPath, home)
	reading.FiveHour = currentStatuslineWindow(in.RateLimits.FiveHour, reference)
	reading.SevenDay = currentStatuslineWindow(in.RateLimits.SevenDay, reference)
	// Only absent windows make an empty delivery. A window that is present
	// but expired or out of range proves nothing.
	empty := in.RateLimits.FiveHour == nil && in.RateLimits.SevenDay == nil
	if reading.FiveHour == nil && reading.SevenDay == nil && !empty {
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

// A reading confirms only the windows it reports. An unchanged value can
// skip a write only for the same source and session within the refresh interval.
func (e statuslineEntry) mergeWindow(old, next *statuslineWindow) *statuslineWindow {
	if next == nil || old != nil && old.ObservedAt.After(e.ObservedAt) {
		return old
	}
	next.ObservedAt, next.Source, next.TranscriptPath = e.ObservedAt, e.Source, e.TranscriptPath
	// A resumed transcript can change logins without changing the percentage.
	// Its observation time selects the login on the board.
	if old != nil && windowsEqual(old, next) {
		boundStream := e.Source == claudeStreamSource && e.TranscriptPath != ""
		if e.ObservedAt.Equal(old.ObservedAt) || !boundStream && e.ObservedAt.Sub(old.ObservedAt) < statuslineRefreshAfter {
			return old
		}
	}
	return next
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
	if a.Source != b.Source || a.TranscriptPath != b.TranscriptPath {
		return false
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
	// Old status-line records bound the whole entry to one transcript.
	// A stream's entry-level path could belong to an earlier terminal.
	for _, e := range f.Homes {
		for _, w := range []*statuslineWindow{e.FiveHour, e.SevenDay} {
			if w == nil {
				continue
			}
			if w.ObservedAt.IsZero() {
				w.ObservedAt = e.ObservedAt
			}
			if w.Source == "" {
				w.Source = e.source()
			}
			if w.TranscriptPath == "" && w.Source == statuslineSource {
				w.TranscriptPath = e.TranscriptPath
			}
		}
	}
	return f, true, nil
}

// usageResultWithoutStatusline keeps Claude identity facts while removing
// the independent status-line facts merged by LoadFacts, empty reports
// included.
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
		out.Windows = appendCurrentStatuslineWindow(out.Windows, home, entry.FiveHour, "five_hour", usage.Window5h, 300, now)
		out.Windows = appendCurrentStatuslineWindow(out.Windows, home, entry.SevenDay, "seven_day", usage.WindowWeekly, 10080, now)
		for _, path := range slices.Sorted(maps.Keys(entry.NoNumbers)) {
			run := entry.NoNumbers[path]
			if run.ObservedAt.After(now) || now.Sub(run.ObservedAt) > statuslineStaleAfter {
				continue
			}
			out.EmptyReports = append(out.EmptyReports, usage.Fact[usage.EmptyReport]{
				Account:  usage.Account{Provider: claudeProvider, Home: home, TranscriptPath: path},
				Value:    usage.EmptyReport{Since: run.Since},
				Evidence: usage.Evidence{Source: statuslineSource, Contract: statuslineContract, ObservedAt: run.ObservedAt},
			})
		}
	}
	return out
}

func appendCurrentStatuslineWindow(out []usage.Fact[usage.Window], home string, w *statuslineWindow, slot, kind string, minutes int64, now time.Time) []usage.Fact[usage.Window] {
	if w == nil || w.ResetsAt != nil && !now.Before(*w.ResetsAt) || w.ResetsAt == nil && now.Sub(w.ObservedAt) > statuslineStaleAfter {
		return out
	}
	acct := usage.Account{Provider: claudeProvider, Home: home, TranscriptPath: w.TranscriptPath}
	ev := usage.Evidence{Source: w.Source, Contract: statuslineContract, ObservedAt: w.ObservedAt}
	if w.Source == claudeStreamSource {
		ev.Contract = claudeStreamContract
	}
	v := usage.Window{LimitID: claudeProvider, Slot: slot, Reported: usage.Present, Kind: kind,
		DurationMinutes: usage.Some(minutes), UsedPercent: usage.Some(w.UsedPercent)}
	if w.ResetsAt != nil {
		v.ResetsAt = usage.Some(*w.ResetsAt)
	}
	return append(out, usage.Fact[usage.Window]{Account: acct, Value: v, Evidence: ev})
}
