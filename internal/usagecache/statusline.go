package usagecache

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/usage"
)

// Names shared with the plan-limit projection.
const (
	// The cross-slice provider value remains a literal here until the shared
	// constant lands; this slice does not own that declaration.
	claudeProvider        = "claude"
	statuslineSource      = "claude-statusline"
	statuslineContract    = "claude-statusline-v1"
	statuslineFactFile    = "claude-statusline-v1.json"
	maxClaudeStatuslineIn = 1 << 20
)

type statuslineFileV1 struct {
	Schema int                        `json:"schema"`
	Homes  map[string]statuslineEntry `json:"homes"`
}

type statuslineEntry struct {
	ObservedAt time.Time         `json:"observed_at"`
	FiveHour   *statuslineWindow `json:"five_hour,omitempty"`
	SevenDay   *statuslineWindow `json:"seven_day,omitempty"`
	SpendLimit *statuslineCap    `json:"spend_limit,omitempty"`
}

type statuslineWindow struct {
	UsedPercent float64    `json:"used_percent"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
}

type statuslineCap struct {
	UsedPercent *float64   `json:"used_percent,omitempty"`
	UsedUSD     string     `json:"used_usd,omitempty"`
	LimitUSD    string     `json:"limit_usd,omitempty"`
	Period      string     `json:"period,omitempty"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
}

// statuslineInput mirrors only the documented Claude fields persisted by
// the relay. No session text or account identity is persisted.
type statuslineInput struct {
	TranscriptPath string `json:"transcript_path"`
	RateLimits     *struct {
		FiveHour   *statuslineWindowInput `json:"five_hour"`
		SevenDay   *statuslineWindowInput `json:"seven_day"`
		SpendLimit *statuslineCapInput    `json:"spend_limit"`
	} `json:"rate_limits"`
}

type statuslineWindowInput struct {
	UsedPercent *float64 `json:"used_percentage"`
	ResetsAt    *int64   `json:"resets_at"`
}

type statuslineCapInput struct {
	UsedPercent *float64 `json:"used_percentage"`
	UsedUSD     *string  `json:"used_usd"`
	LimitUSD    *string  `json:"limit_usd"`
	Period      string   `json:"period"`
	ResetsAt    *int64   `json:"resets_at"`
}

// RecordClaudeStatusline persists one Claude status-line reading through
// the AMQ user home. Input and storage errors require no status-line UI.
func RecordClaudeStatusline(data []byte) error {
	root, err := amqhome.EnsureDir()
	if err != nil {
		return err
	}
	return recordClaudeStatuslineAt(data, time.Now(), root)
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
	e, ok := statuslineReading(in, now)
	if !ok {
		return nil
	}
	path := filepath.Join(root, "usage", statuslineFactFile)
	previous, found, readErr := readStatuslineFile(path)
	if readErr != nil {
		return readErr
	}
	if old, exists := previous.Homes[home]; exists && entriesEqualValues(old, e) {
		// The timestamp records when this value arrived, not the last time
		// an identical status-line refresh happened.
		e.ObservedAt = old.ObservedAt
	}
	if found && previous.Equal(home, e) {
		return nil
	}
	old := previous
	if old.Homes == nil {
		old.Homes = make(map[string]statuslineEntry)
	}
	delete(old.Homes, home)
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

func statuslineReading(in statuslineInput, now time.Time) (statuslineEntry, bool) {
	observed := now.UTC().Truncate(time.Second)
	// Fractional-second input epochs are before this instant, while
	// truncated integer reset times still survive until that second passes.
	reference := observed.Add(-time.Nanosecond)
	var reading statuslineEntry
	reading.FiveHour = currentStatuslineWindow(in.RateLimits.FiveHour, reference)
	reading.SevenDay = currentStatuslineWindow(in.RateLimits.SevenDay, reference)
	if s := in.RateLimits.SpendLimit; s != nil && (s.ResetsAt == nil || !statuslineTime(*s.ResetsAt).Before(reference)) {
		cap := statuslineCap{Period: s.Period}
		if p, ok := statuslinePercent(s.UsedPercent); ok {
			cap.UsedPercent = &p
		}
		cap.UsedUSD = statuslineDecimal(s.UsedUSD)
		cap.LimitUSD = statuslineDecimal(s.LimitUSD)
		if s.ResetsAt != nil {
			t := statuslineTime(*s.ResetsAt)
			cap.ResetsAt = &t
		}
		if cap.UsedPercent != nil || cap.UsedUSD != "" || cap.LimitUSD != "" || cap.Period != "" || cap.ResetsAt != nil {
			reading.SpendLimit = &cap
		}
	}
	if reading.FiveHour == nil && reading.SevenDay == nil && reading.SpendLimit == nil {
		return statuslineEntry{}, true
	}
	reading.ObservedAt = observed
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
	return *p, p != nil && !math.IsNaN(*p) && !math.IsInf(*p, 0)
}

func statuslineDecimal(v *string) string {
	if v != nil && *v != "" {
		if _, err := strconv.ParseFloat(*v, 64); err == nil {
			return *v
		}
	}
	return ""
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

func (f statuslineFileV1) Equal(home string, wanted statuslineEntry) bool {
	got, ok := f.Homes[home]
	return ok && entriesEqual(got, wanted)
}

func statuslineEntryEmpty(e statuslineEntry) bool {
	return e.ObservedAt.IsZero() && e.FiveHour == nil && e.SevenDay == nil && e.SpendLimit == nil
}

func entriesEqual(a, b statuslineEntry) bool {
	return a.ObservedAt.Equal(b.ObservedAt) && entriesEqualValues(a, b)
}

func entriesEqualValues(a, b statuslineEntry) bool {
	if !windowsEqual(a.FiveHour, b.FiveHour) || !capsEqual(a.SpendLimit, b.SpendLimit) {
		return false
	}
	return windowsEqual(a.SevenDay, b.SevenDay)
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

func capsEqual(a, b *statuslineCap) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.UsedUSD == b.UsedUSD && a.LimitUSD == b.LimitUSD && a.Period == b.Period &&
		percentEqual(a.UsedPercent, b.UsedPercent) && timesEqual(a.ResetsAt, b.ResetsAt)
}

func percentEqual(a, b *float64) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func timesEqual(a, b *time.Time) bool {
	return a == b || a != nil && b != nil && a.Equal(*b)
}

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
		return statuslineFileV1{}, false, errors.New("invalid Claude status-line cache")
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
		if f.Evidence.Source != statuslineSource && (f.Account.Provider != "" || f.Evidence.Source != "") {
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
		ev := usage.Evidence{Source: statuslineSource, Contract: statuslineContract, ObservedAt: entry.ObservedAt}
		acct := usage.Account{Provider: claudeProvider, Home: home}
		out.Windows = appendCurrentStatuslineWindow(out.Windows, acct, ev, entry.FiveHour, "five_hour", usage.Window5h, 300, now)
		out.Windows = appendCurrentStatuslineWindow(out.Windows, acct, ev, entry.SevenDay, "seven_day", usage.WindowWeekly, 10080, now)
		if cap := entry.SpendLimit; cap != nil && (cap.ResetsAt == nil || now.Before(*cap.ResetsAt)) {
			m := usage.Money{LimitID: "spend_limit", Kind: usage.MoneyCap, Unit: "USD"}
			m.Amount = optionalString(cap.UsedUSD)
			m.Limit = optionalString(cap.LimitUSD)
			if cap.UsedPercent != nil {
				m.RemainingPercent = usage.Some(100 - *cap.UsedPercent)
			}
			if cap.ResetsAt != nil {
				m.ResetsAt = usage.Some(*cap.ResetsAt)
			}
			out.Money = append(out.Money, usage.Fact[usage.Money]{Account: acct, Value: m, Evidence: ev})
		}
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

func optionalString(value string) usage.Field[string] {
	if value == "" {
		return usage.Field[string]{}
	}
	return usage.Some(value)
}
