package usagecache

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/usage"
)

// A stream event feeds the same per-home quota facts as a status line. Each
// window keeps its newest observation when a partial report omits the other.
func TestClaudeRateLimitEventFactsAndNewestSource(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".amq")
	home := filepath.Join(t.TempDir(), "claude")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(home, "projects", "work", "one.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	terminal := filepath.Join(home, "projects", "work", "terminal.jsonl")
	observed := time.Unix(2000000000, 0).UTC()
	reset5h := observed.Add(2 * time.Hour).Unix()
	reset7d := observed.Add(48 * time.Hour).Unix()
	statusline := []byte(fmt.Sprintf(`{"transcript_path":%q,"rate_limits":{"five_hour":{"used_percentage":10,"resets_at":%d},"seven_day":{"used_percentage":20,"resets_at":%d}}}`, terminal, reset5h, reset7d))
	if err := recordClaudeStatuslineAt(statusline, observed, root); err != nil {
		t.Fatal(err)
	}
	unified := []byte(fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.4,"resetsAt":%d},"seven_day":{"utilization":0.5,"resetsAt":%d}},"usageScopes":{"included":["ignored"]}}}`, reset5h, reset7d))
	if err := recordClaudeRateLimitEventAt(home, transcript, unified, observed.Add(time.Minute), root); err != nil {
		t.Fatal(err)
	}
	older := []byte(fmt.Sprintf(`{"transcript_path":%q,"rate_limits":{"five_hour":{"used_percentage":90,"resets_at":%d},"seven_day":{"used_percentage":90,"resets_at":%d}}}`, terminal, reset5h, reset7d))
	if err := recordClaudeStatuslineAt(older, observed.Add(30*time.Second), root); err != nil {
		t.Fatal(err)
	}
	fallback := []byte(fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"rateLimitType":"five_hour","utilization":0.7,"resetsAt":%d}}`, reset5h))
	if err := recordClaudeRateLimitEventAt(home, transcript, fallback, observed.Add(2*time.Minute), root); err != nil {
		t.Fatal(err)
	}
	partial := []byte(fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"resetsAt":%d},"seven_day":{"utilization":0.6,"resetsAt":%d}}}}`, reset5h, reset7d))
	if err := recordClaudeRateLimitEventAt(home, transcript, partial, observed.Add(3*time.Minute), root); err != nil {
		t.Fatal(err)
	}
	// A report with no utilization is not a zero and leaves the entry intact.
	if err := recordClaudeRateLimitEventAt(home, transcript, []byte(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{},"seven_day":{}}}}`), observed.Add(4*time.Minute), root); err != nil {
		t.Fatal(err)
	}
	store, err := New(filepath.Join(root, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	canonicalHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	got := statuslineFactsAt(store, observed.Add(5*time.Minute)).ForHome(claudeProvider, canonicalHome)
	if len(got.Windows) != 2 {
		t.Fatalf("windows = %+v; want both known windows", got.Windows)
	}
	for _, f := range got.Windows {
		if f.Account.TranscriptPath != filepath.Join(canonicalHome, "projects", "work", "one.jsonl") {
			t.Fatalf("stream transcript = %q, want the print session", f.Account.TranscriptPath)
		}
		if f.Evidence.Source != claudeStreamSource || f.Evidence.Contract != claudeStreamContract {
			t.Fatalf("evidence = %+v; want stream source", f.Evidence)
		}
		switch f.Value.Kind {
		case usage.Window5h:
			if f.Value.UsedPercent.Value != 70 || !f.Evidence.ObservedAt.Equal(observed.Add(2*time.Minute)) {
				t.Fatalf("five-hour window = %+v, evidence = %+v; want 70 at the fallback observation", f.Value, f.Evidence)
			}
		case usage.WindowWeekly:
			if f.Value.UsedPercent.Value != 60 || !f.Evidence.ObservedAt.Equal(observed.Add(3*time.Minute)) {
				t.Fatalf("seven-day window = %+v, evidence = %+v; want 60 at the partial observation", f.Value, f.Evidence)
			}
		}
	}
}

// A partial stream event must not refresh or relabel an omitted window.
func TestClaudeRateLimitEventPreservesOmittedWindowObservation(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".amq")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	canonicalHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(home, "projects", "work", "one.jsonl")
	observed := time.Date(2033, time.January, 1, 12, 0, 0, 200_000_000, time.UTC)
	statusline := []byte(fmt.Sprintf(`{"transcript_path":%q,"rate_limits":{"five_hour":{"used_percentage":10},"seven_day":{"used_percentage":20}}}`, transcript))
	if err := recordClaudeStatuslineAt(statusline, observed, root); err != nil {
		t.Fatal(err)
	}
	fiveHourOnly := []byte(`{"type":"rate_limit_event","rate_limit_info":{"rateLimitType":"five_hour","utilization":0.7}}`)
	store, err := New(filepath.Join(root, "usage"))
	if err != nil {
		t.Fatal(err)
	}

	if err := recordClaudeRateLimitEventAt(home, "", fiveHourOnly, observed.Add(10*time.Minute), root); err != nil {
		t.Fatal(err)
	}
	mixed := statuslineFactsAt(store, observed.Add(11*time.Minute)).ForHome(claudeProvider, canonicalHome)
	if len(mixed.Windows) != 2 {
		t.Fatalf("windows at 12:11 = %+v; want both", mixed.Windows)
	}
	for _, fact := range mixed.Windows {
		switch fact.Value.Kind {
		case usage.Window5h:
			// Review of #3237: a home-only stream inherited the previous terminal's login.
			if fact.Account.TranscriptPath != "" {
				t.Errorf("unbound stream inherited transcript %q", filepath.Base(fact.Account.TranscriptPath))
			}
			if fact.Evidence.Source != claudeStreamSource || !fact.Evidence.ObservedAt.Equal(observed.Add(10*time.Minute)) {
				t.Fatalf("five-hour evidence = %+v; want fresh stream observation", fact.Evidence)
			}
		case usage.WindowWeekly:
			if fact.Account.TranscriptPath != filepath.Join(canonicalHome, "projects", "work", "one.jsonl") {
				t.Error("carried weekly reading lost its original terminal transcript")
			}
			if fact.Evidence.Source != statuslineSource || !fact.Evidence.ObservedAt.Equal(observed) {
				t.Fatalf("carried weekly evidence = %+v; want original status-line observation", fact.Evidence)
			}
		}
	}

	if err := recordClaudeRateLimitEventAt(home, "", fiveHourOnly, observed.Add(20*time.Minute), root); err != nil {
		t.Fatal(err)
	}
	fresh := statuslineFactsAt(store, observed.Add(21*time.Minute)).ForHome(claudeProvider, canonicalHome)
	if len(fresh.Windows) != 1 || fresh.Windows[0].Value.Kind != usage.Window5h ||
		fresh.Windows[0].Evidence.Source != claudeStreamSource || !fresh.Windows[0].Evidence.ObservedAt.Equal(observed.Add(20*time.Minute)) {
		t.Fatalf("windows at 12:21 = %+v; want only the fresh five-hour stream window", fresh.Windows)
	}
}
