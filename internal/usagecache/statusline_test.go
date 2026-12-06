package usagecache

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	observed := time.Now().UTC().Truncate(time.Second)
	transcriptPath := filepath.Join(claudeHome, "projects", "work", "one.jsonl")
	reset5h := observed.Add(time.Hour).Unix()
	resetWeekly := observed.Add(24 * time.Hour).Unix()
	input := []byte(fmt.Sprintf(`{"transcript_path":%q,"rate_limits":{"five_hour":{"used_percentage":12.5,"resets_at":%d},"seven_day":{"used_percentage":50,"resets_at":%d},"spend_limit":{"used_percentage":25,"used_usd":"125.00","limit_usd":"500.00","period":"monthly","resets_at":%d}}}`, transcriptPath, reset5h, resetWeekly, resetWeekly))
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
	if gotPath := f.Windows[0].Account.TranscriptPath; gotPath != transcriptPath {
		t.Fatalf("account transcript_path = %q; want stored path %q", gotPath, transcriptPath)
	}
	if w := f.Windows[0].Value; w.Kind != usage.Window5h || w.UsedPercent.Value != 12.5 || w.Slot != "five_hour" {
		t.Fatalf("5h window = %+v", w)
	}
	if w := f.Windows[1].Value; w.Kind != usage.WindowWeekly || w.UsedPercent.Value != 50 || w.Slot != "seven_day" {
		t.Fatalf("weekly window = %+v", w)
	}
	if len(f.Money) != 0 {
		t.Fatalf("spend cap = %+v; relay omits gateway money", f.Money)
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
		t.Fatal("same value rewrote the cache during the refresh interval")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Homes map[string]struct {
			TranscriptPath string `json:"transcript_path"`
		} `json:"homes"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if entry := stored.Homes[claudeHome]; entry.TranscriptPath != transcriptPath {
		t.Fatalf("stored transcript_path = %q", entry.TranscriptPath)
	}
	got2, err := store.LoadFacts()
	if err != nil || len(got2.ForHome("claude", claudeHome).Windows) != 2 {
		t.Fatalf("reloaded Claude facts = %+v, %v", got2, err)
	}
	got = statuslineFactsAt(store, time.Unix(reset5h, 0))
	if f := got.ForHome("claude", claudeHome); len(f.Windows) != 1 || f.Windows[0].Value.Kind != usage.WindowWeekly || len(f.Money) != 0 {
		t.Fatalf("at first reset = %+v; want weekly only", f)
	}
	got = statuslineFactsAt(store, time.Unix(resetWeekly, 0))
	if f := got.ForHome("claude", claudeHome); len(f.Windows) != 0 || len(f.Money) != 0 {
		t.Fatalf("at second reset = %+v; want no facts", f)
	}
}

func statuslineFactsAt(s Store, now time.Time) usage.Result {
	return s.loadStatuslineFacts(now)
}

// A reading without a reset lasts only for the board freshness interval.
func TestClaudeStatuslineWithoutResetAgesOut(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".amq")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := New(filepath.Join(root, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	claudeHome := filepath.Join(t.TempDir(), "claude")
	if err := os.Mkdir(claudeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	observed := time.Unix(2000000000, 0).UTC()
	input := []byte(`{"transcript_path":"` + filepath.ToSlash(filepath.Join(claudeHome, "projects", "work", "one.jsonl")) + `","rate_limits":{"five_hour":{"used_percentage":12.5},"seven_day":{"used_percentage":50,"resets_at":4000000000},"spend_limit":{"used_percentage":25,"used_usd":"125.00"}}}`)
	if err := recordClaudeStatuslineAt(input, observed, root); err != nil {
		t.Fatal(err)
	}
	atBound := statuslineFactsAt(store, observed.Add(15*time.Minute))
	if len(atBound.Windows) != 2 || len(atBound.Money) != 0 {
		t.Fatalf("at freshness bound = %+v; want window and reset-bearing window", atBound)
	}
	pastBound := statuslineFactsAt(store, observed.Add(15*time.Minute+time.Nanosecond))
	if len(pastBound.Windows) != 1 || len(pastBound.Money) != 0 {
		t.Fatalf("past freshness bound = %+v; want no window", pastBound)
	}
	path := filepath.Join(root, "usage", statuslineFactFile)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	refreshAt := observed.Add(5 * time.Minute)
	if err := recordClaudeStatuslineAt(input, refreshAt, root); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if before.ModTime().Equal(after.ModTime()) {
		t.Fatal("refresh-bound confirmation did not rewrite the cache")
	}
	confirmed := statuslineFactsAt(store, observed.Add(statuslineStaleAfter+time.Minute))
	if len(confirmed.Windows) != 2 {
		t.Fatalf("confirmed no-reset reading expired: %+v", confirmed.Windows)
	}
	if got := confirmed.Windows[0].Evidence.ObservedAt; !got.Equal(refreshAt) {
		t.Fatalf("confirmed observation = %v; want %v", got, refreshAt)
	}
}

// An absent or out-of-range percentage cannot become a persisted reading.
func TestClaudeStatuslineCanonicalizesPathAndHealsCorruptCache(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".amq")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "usage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	realHome := filepath.Join(t.TempDir(), "claude")
	if err := os.Mkdir(realHome, 0o700); err != nil {
		t.Fatal(err)
	}
	realHome, err := filepath.EvalSymlinks(realHome)
	if err != nil {
		t.Fatal(err)
	}
	linkHome := filepath.Join(t.TempDir(), "claude-link")
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}
	inPath := func(home string) []byte {
		return []byte(`{"transcript_path":"` + filepath.ToSlash(filepath.Join(home, "projects", "work", "one.jsonl")) + `","rate_limits":{"five_hour":{"used_percentage":12.5}}}`)
	}
	observed := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(dir, statuslineFactFile)
	for _, raw := range []string{"{", `{"schema":2,"homes":{}}`} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := recordClaudeStatuslineAt(inPath(linkHome), observed, root); err != nil {
			t.Fatalf("heal corrupt cache: %v", err)
		}
		stored, found, err := readStatuslineFile(path)
		if err != nil || !found {
			t.Fatalf("healed cache: found=%v err=%v", found, err)
		}
		entry := stored.Homes[realHome]
		want := filepath.Join(realHome, "projects", "work", "one.jsonl")
		if entry.TranscriptPath != want {
			t.Fatalf("stored transcript = %q; want %q", entry.TranscriptPath, want)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("healed cache mode: %v %v", info, err)
		}
	}
	unsafeTarget := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(unsafeTarget, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(unsafeTarget, path); err != nil {
		t.Fatal(err)
	}
	if err := recordClaudeStatuslineAt(inPath(linkHome), observed, root); err == nil {
		t.Fatal("symlink cache was rewritten; want refusal")
	}
}

func TestClaudeStatuslineRejectsInvalidPercentages(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".amq")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	claudeHome := filepath.Join(t.TempDir(), "claude")
	if err := os.Mkdir(claudeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	tests := []string{
		`"five_hour":{"used_percentage":150}`,
		`"five_hour":{"resets_at":2000000000}`,
		`"seven_day":{"used_percentage":-1}`,
		`{}`,
	}
	for _, limits := range tests {
		input := []byte(`{"transcript_path":"` + filepath.ToSlash(filepath.Join(claudeHome, "projects", "work", "one.jsonl")) + `","rate_limits":{` + limits + `}}`)
		if err := recordClaudeStatuslineAt(input, time.Unix(1999990000, 0).UTC(), root); err != nil {
			t.Fatal(err)
		}
		store, err := New(filepath.Join(root, "usage"))
		if err != nil {
			t.Fatal(err)
		}
		got := statuslineFactsAt(store, time.Unix(1999990000, 0).UTC())
		if strings.Contains(limits, "five_hour") && len(got.Windows) != 0 {
			t.Fatalf("invalid window propagated: %s -> %+v", limits, got.Windows)
		}
		if strings.Contains(limits, "seven_day") && len(got.Windows) != 0 {
			t.Fatalf("invalid weekly window propagated: %s -> %+v", limits, got.Windows)
		}
		if _, err := os.Stat(filepath.Join(root, "usage", statuslineFactFile)); !os.IsNotExist(err) {
			t.Fatalf("invalid/no reading created cache: %s: %v", limits, err)
		}
	}
	for _, limits := range []string{`"five_hour":{"used_percentage":-1}`, `{}`} {
		root := filepath.Join(t.TempDir(), ".amq")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(root, "usage")
		store, err := New(dir)
		if err != nil {
			t.Fatal(err)
		}
		valid := []byte(`{"transcript_path":"` + filepath.ToSlash(filepath.Join(claudeHome, "projects", "work", "one.jsonl")) + `","rate_limits":{"five_hour":{"used_percentage":10},"seven_day":{"used_percentage":20}}}`)
		observed := time.Unix(1999990000, 0).UTC()
		if err := recordClaudeStatuslineAt(valid, observed, root); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, statuslineFactFile)
		before, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		invalid := []byte(`{"transcript_path":"` + filepath.ToSlash(filepath.Join(claudeHome, "projects", "work", "one.jsonl")) + `","rate_limits":{` + limits + `}}`)
		if err := recordClaudeStatuslineAt(invalid, observed, root); err != nil {
			t.Fatal(err)
		}
		after, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !before.ModTime().Equal(after.ModTime()) {
			t.Fatalf("invalid/no reading rewrote the cache: %s", limits)
		}
		got := statuslineFactsAt(store, observed)
		if len(got.Windows) != 2 {
			t.Fatalf("invalid/no reading erased current windows: %s -> %+v", limits, got.Windows)
		}
	}
}
