package usage_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	facts "github.com/avivsinai/agent-message-queue/usage"
)

// C gate #6: a configured Claude home symlink still reads every login, not
// just the one most recently saved in the harness's plan observation.
func TestClaudeIdentitySessionsWithConfiguredHomeSymlink(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 2, 0, 0, time.UTC)
	user := func(id, at string) string {
		return `{"type":"user","timestamp":"` + at + `","sessionId":"session","cwd":"/work","version":"2.1.267","accountUuid":"` + id + `","organizationUuid":"org","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool"}]}}` + "\n"
	}
	price := func(id, at string) string {
		return `{"type":"assistant","timestamp":"` + at + `","sessionId":"session","cwd":"/work","version":"2.1.267","message":{"id":"` + id + `","model":"claude-opus-4-8","usage":{"input_tokens":100,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}}}` + "\n"
	}
	home := t.TempDir()
	path := filepath.Join(home, "projects", "-work", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := user("one", "2026-01-02T12:00:00Z") + price("one", "2026-01-02T12:00:01Z") + user("two", "2026-01-02T12:01:00Z") + price("two", "2026-01-02T12:01:01Z")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	roots := []string{"/work"}
	cfg := usage.DefaultConfig(home)
	cfg.Homes[usage.Claude] = []string{home}
	assertSessionKeys(t, usage.Read(cfg, now, roots, nil), map[string]int64{
		"anthropic:" + facts.RemoteKey(facts.ProviderClaude, "one\x00org")[:8]: 100,
		"anthropic:" + facts.RemoteKey(facts.ProviderClaude, "two\x00org")[:8]: 100,
	})
	if runtime.GOOS != "windows" {
		alias := filepath.Join(t.TempDir(), "claude-alias")
		if err := os.Symlink(home, alias); err != nil {
			t.Fatal(err)
		}
		cfg := usage.DefaultConfig(home)
		cfg.Homes[usage.Claude] = []string{alias}
		assertSessionKeys(t, usage.Read(cfg, now, roots, nil), map[string]int64{
			"anthropic:" + facts.RemoteKey(facts.ProviderClaude, "one\x00org")[:8]: 100,
			"anthropic:" + facts.RemoteKey(facts.ProviderClaude, "two\x00org")[:8]: 100,
		})
	}
}

func assertSessionKeys(t *testing.T, report usage.Report, want map[string]int64) {
	t.Helper()
	got := map[string]int64{}
	for _, a := range report.Accounts {
		for _, s := range a.Sessions {
			totals, _ := s.Totals(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC))
			got[s.AccountKey] = totals.Fresh()
		}
	}
	if len(got) != len(want) {
		t.Fatalf("identity sessions = %v, want %v", got, want)
	}
	for key, count := range want {
		if got[key] != count {
			t.Errorf("%s counted=%d want=%d", key, got[key], count)
		}
	}
}
