package usage

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func claudeUserRow(id, org, at string) string {
	return `{"type":"user","timestamp":"` + at + `","sessionId":"session","cwd":"/work","version":"2.1.267","accountUuid":"` + id + `","organizationUuid":"` + org + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool"}]}}`
}
func claudeUsageRow(id, at string, in int64) string {
	return `{"type":"assistant","timestamp":"` + at + `","sessionId":"session","cwd":"/work","version":"2.1.267","message":{"id":"` + id + `","model":"claude-opus-4-8","usage":{"input_tokens":` + strconv.FormatInt(in, 10) + `,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}}}`
}

func TestReadClaudeSplitsSpendByLogin(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	path := filepath.Join(home, "projects", "-work", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	at := func(i int) string {
		return now.Add(-10*time.Minute + time.Duration(i)*time.Minute).Format(time.RFC3339)
	}
	raw := claudeUsageRow("before", at(0), 100) + "\n" + claudeUserRow("one", "org", at(1)) + "\n" + claudeUsageRow("one", at(2), 200) + "\n" + claudeUserRow("two", "org", at(3)) + "\n" + claudeUsageRow("two", at(4), 300) + "\n"
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	rep := read(Config{Homes: map[string][]string{Claude: {home}}, BudgetWall: time.Second}, now, []string{"/work"}, nil, func() time.Time { return now })
	got := map[string]int64{}
	for _, a := range rep.Accounts {
		for _, s := range a.Sessions {
			c, _ := s.Totals(now.Add(-span), now)
			got[s.AccountKey] = c.Fresh()
		}
	}
	a, b := RemoteKey("claude", "one\x00org")[:8], RemoteKey("claude", "two\x00org")[:8]
	want := map[string]int64{"anthropic:" + a: 200, "anthropic:" + b: 300, "anthropic@" + home + "#unattributed": 100}
	if len(got) != len(want) {
		t.Fatalf("got sessions %#v accounts=%+v", got, rep.Accounts)
	}
	for key, fresh := range want {
		if got[key] != fresh {
			t.Errorf("%s fresh=%d want=%d; all=%#v", key, got[key], fresh, got)
		}
	}
	for _, s := range rep.Accounts[0].Sessions {
		switch s.AccountKey {
		case "anthropic:" + a:
			if len(s.IdentityMarks) != 1 || s.IdentityMarks[0].RemoteKey != RemoteKey("claude", "one\x00org") {
				t.Errorf("first identity marks = %+v", s.IdentityMarks)
			}
		case "anthropic:" + b:
			if s.OrgKey != RemoteKey("claude", "org") {
				t.Errorf("org key = %q", s.OrgKey)
			}
		}
	}
}

func TestReadCodexSessionCreatorIdentity(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "sessions", "2026", "12", "06", "rollout-2026-12-06T11-58-00-thread.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	h := `{"type":"session_meta","payload":{"id":"thread","cwd":"/work","cli_version":"0.163.0","creator_account_id":"login","model_provider":"Gateway","source":"cli"}}` + "\n"
	u := `{"timestamp":"2026-12-06T11:59:00Z","type":"token_usage_record","payload":{"thread_id":"thread","session_id":"thread","turn_id":"turn","response_id":"response","model":"gpt-6.2-sol","usage":{"input_tokens":100,"cached_input_tokens":0,"output_tokens":0,"total_tokens":100}}}` + "\n"
	if err := os.WriteFile(path, []byte(h+u), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	rep := read(Config{Homes: map[string][]string{Codex: {home}}, BudgetWall: time.Second}, now, []string{"/work"}, nil, func() time.Time { return now })
	if len(rep.Accounts) != 1 || len(rep.Accounts[0].Sessions) != 1 {
		t.Fatalf("accounts=%+v", rep.Accounts)
	}
	s := rep.Accounts[0].Sessions[0]
	remote := RemoteKey("codex", "login")
	if s.Provider != "gateway" || s.RemoteKey != remote || s.AccountKey != "gateway:"+remote[:8] {
		t.Fatalf("session identity=%+v", s)
	}
	c, _ := s.Totals(now.Add(-span), now)
	if c.Fresh() != 100 {
		t.Fatalf("fresh=%d", c.Fresh())
	}
}

func TestReadPiSplitsByProviderWithModelChangeFallback(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	path := filepath.Join(home, "agent", "sessions", "--work--", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	header := `{"type":"session","version":3,"id":"session","cwd":"/work"}`
	change := `{"type":"model_change","provider":"Gateway"}`
	assistant := func(id, provider string, in int64) string {
		return `{"type":"message","id":"` + id + `","timestamp":"2026-12-06T11:5` + strconv.FormatInt(in/100, 10) + `:00Z","message":{"role":"assistant","provider":"` + provider + `","model":"m","usage":{"input":` + strconv.FormatInt(in, 10) + `,"output":0,"cacheRead":0,"cacheWrite":0}}}`
	}
	raw := header + "\n" + change + "\n" + assistant("one", "", 100) + "\n" + assistant("two", "Anthropic", 200) + "\n" + assistant("three", "internal", 300) + "\n"
	if err := os.WriteFile(path, []byte(raw+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	rep := read(Config{Homes: map[string][]string{Pi: {home}}, BudgetWall: time.Second}, now, []string{"/work"}, nil, func() time.Time { return now })
	got := map[string]int64{}
	for _, a := range rep.Accounts {
		for _, s := range a.Sessions {
			c, _ := s.Totals(now.Add(-span), now)
			got[s.AccountKey] = c.Fresh()
		}
	}
	want := map[string]int64{"gateway@" + home: 100, "anthropic@" + home: 200, "internal@" + home: 300}
	if len(got) != len(want) {
		t.Fatalf("got=%#v", got)
	}
	for key, fresh := range want {
		if got[key] != fresh {
			t.Errorf("%s=%d want %d; sessions=%+v", key, got[key], fresh, rep.Accounts[0].Sessions)
		}
	}
}
