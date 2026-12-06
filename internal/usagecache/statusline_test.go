package usagecache

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/usage"
)

// A Claude reading survives a later Codex fact publication, appears on a
// second store's read, and expires at each reported reset independently.
func TestClaudeStatuslineFactsHotReloadAndExpire(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	store, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	claudeHome := filepath.Join(t.TempDir(), "claude")
	if err := os.Mkdir(claudeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	claudeHome, err = filepath.EvalSymlinks(claudeHome)
	if err != nil {
		t.Fatal(err)
	}
	observed := time.Unix(2000000000-3600, 0).UTC()
	input := []byte(`{"transcript_path":"` + filepath.ToSlash(filepath.Join(claudeHome, "projects", "work", "one.jsonl")) + `","rate_limits":{"five_hour":{"used_percentage":12.5,"resets_at":2000000000},"seven_day":{"used_percentage":50,"resets_at":2000000001},"spend_limit":{"used_percentage":25,"used_usd":"125.00","limit_usd":"500.00","period":"monthly","resets_at":2000000002}}}`)
	if err := recordClaudeStatuslineAt(input, observed, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	beforeSave, err := store.LoadFacts()
	if err != nil || len(beforeSave.ForHome("claude", claudeHome).Windows) != 2 {
		t.Fatalf("status-line-only load = %+v, %v; want two Claude windows", beforeSave, err)
	}
	if err := store.SaveFacts(usage.Result{Windows: []usage.Fact[usage.Window]{{Account: usage.Account{Provider: usage.ProviderCodex, Home: "codex-home"}}}}); err != nil {
		t.Fatal(err)
	}
	got, err := store.LoadFacts()
	if err != nil {
		t.Fatal(err)
	}
	f := got.ForHome("claude", claudeHome)
	if len(f.Windows) != 2 {
		t.Fatalf("windows = %d; want two", len(f.Windows))
	}
	if w := f.Windows[0].Value; w.Kind != usage.Window5h || w.UsedPercent.Value != 12.5 || w.Slot != "five_hour" {
		t.Fatalf("5h window = %+v", w)
	}
	if w := f.Windows[1].Value; w.Kind != usage.WindowWeekly || w.UsedPercent.Value != 50 || w.Slot != "seven_day" {
		t.Fatalf("weekly window = %+v", w)
	}
	if len(f.Money) != 1 || f.Money[0].Value.Amount.Value != "125.00" || f.Money[0].Value.RemainingPercent.Value != 75 {
		t.Fatalf("spend cap = %+v; want exact USD and 75%% remaining", f.Money)
	}
	path := filepath.Join(dir, statuslineFactFile)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := recordClaudeStatuslineAt(input, observed, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("same value rewrote the cache")
	}
	got2, err := store.LoadFacts()
	if err != nil || len(got2.ForHome("claude", claudeHome).Windows) != 2 {
		t.Fatalf("reloaded Claude facts = %+v, %v", got2, err)
	}
	got = statuslineFactsAt(store, time.Unix(2000000000, 0))
	if f := got.ForHome("claude", claudeHome); len(f.Windows) != 1 || f.Windows[0].Value.Kind != usage.WindowWeekly || len(f.Money) != 1 {
		t.Fatalf("at first reset = %+v; want weekly and cap only", f)
	}
	got = statuslineFactsAt(store, time.Unix(2000000001, 0))
	if f := got.ForHome("claude", claudeHome); len(f.Windows) != 0 || len(f.Money) != 1 {
		t.Fatalf("at second reset = %+v; want no windows and one current cap", f)
	}
	got = statuslineFactsAt(store, time.Unix(2000000002, 0))
	if f := got.ForHome("claude", claudeHome); len(f.Money) != 0 {
		t.Fatalf("at cap reset = %+v; want no cap", f)
	}
}

func statuslineFactsAt(s Store, now time.Time) usage.Result {
	return s.loadStatuslineFacts(now)
}
