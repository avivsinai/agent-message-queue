package usagecache

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A stream event feeds the same per-home quota facts as a status line. The
// newest source wins, while a partial report preserves the other known window.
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
	observed := time.Unix(2000000000, 0).UTC()
	reset5h := observed.Add(2 * time.Hour).Unix()
	reset7d := observed.Add(48 * time.Hour).Unix()
	statusline := []byte(fmt.Sprintf(`{"transcript_path":%q,"rate_limits":{"five_hour":{"used_percentage":10,"resets_at":%d},"seven_day":{"used_percentage":20,"resets_at":%d}}}`, transcript, reset5h, reset7d))
	if err := recordClaudeStatuslineAt(statusline, observed, root); err != nil {
		t.Fatal(err)
	}
	unified := []byte(fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.4,"resetsAt":%d},"seven_day":{"utilization":0.5,"resetsAt":%d}},"usageScopes":{"included":["ignored"]}}}`, reset5h, reset7d))
	if err := recordClaudeRateLimitEventAt(home, unified, observed.Add(time.Minute), root); err != nil {
		t.Fatal(err)
	}
	older := []byte(fmt.Sprintf(`{"transcript_path":%q,"rate_limits":{"five_hour":{"used_percentage":90,"resets_at":%d},"seven_day":{"used_percentage":90,"resets_at":%d}}}`, transcript, reset5h, reset7d))
	if err := recordClaudeStatuslineAt(older, observed.Add(30*time.Second), root); err != nil {
		t.Fatal(err)
	}
	fallback := []byte(fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"rateLimitType":"five_hour","utilization":0.7,"resetsAt":%d}}`, reset5h))
	if err := recordClaudeRateLimitEventAt(home, fallback, observed.Add(2*time.Minute), root); err != nil {
		t.Fatal(err)
	}
	partial := []byte(fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"resetsAt":%d},"seven_day":{"utilization":0.6,"resetsAt":%d}}}}`, reset5h, reset7d))
	if err := recordClaudeRateLimitEventAt(home, partial, observed.Add(3*time.Minute), root); err != nil {
		t.Fatal(err)
	}
	// A report with no utilization is not a zero and leaves the entry intact.
	if err := recordClaudeRateLimitEventAt(home, []byte(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{},"seven_day":{}}}}`), observed.Add(4*time.Minute), root); err != nil {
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
		if f.Evidence.Source != claudeStreamSource || f.Evidence.Contract != claudeStreamContract || !f.Evidence.ObservedAt.Equal(observed.Add(3*time.Minute)) {
			t.Fatalf("evidence = %+v; want newest stream observation", f.Evidence)
		}
		switch f.Value.Kind {
		case "five_hour":
			if f.Value.UsedPercent.Value != 70 {
				t.Fatalf("five-hour percent = %v; want 70", f.Value.UsedPercent.Value)
			}
		case "seven_day":
			if f.Value.UsedPercent.Value != 60 {
				t.Fatalf("seven-day percent = %v; want 60", f.Value.UsedPercent.Value)
			}
		}
	}
}
