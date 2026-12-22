package usage

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func claudeUserRow(id, org, at string) string {
	return `{"type":"user","timestamp":"` + at + `","sessionId":"session","cwd":"/work","version":"2.1.267","accountUuid":"` + id + `","organizationUuid":"` + org + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool"}]}}`
}
func claudeUsageRow(id, at string, in int64) string {
	return `{"type":"assistant","timestamp":"` + at + `","sessionId":"session","cwd":"/work","version":"2.1.267","message":{"id":"` + id + `","model":"claude-opus-4-8","usage":{"input_tokens":` + strconv.FormatInt(in, 10) + `,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}}}`
}

// Staff gate regression: repeated observations of one login are a single change point.
// zrqx: a native session-owner row has no timestamp. Subsequent dated
// spend establishes the first observed time of its login.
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
	raw := claudeUsageRow("before", at(0), 100) + "\n" + claudeUserRow("one", "org", at(1)) + "\n" + claudeUserRow("one", "org", at(2)) + "\n" + claudeUsageRow("one", at(2), 200) + "\n" + `{"type":"session-owner","sessionId":"session","accountUuid":"two","organizationUuid":"org"}` + "\n" + claudeUsageRow("two", at(4), 300) + "\n"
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
	want := map[string]int64{"anthropic:" + a: 200, "anthropic:" + b: 300, "anthropic@" + CanonicalHome(home) + "#unattributed": 100}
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
			if len(s.IdentityMarks) != 2 || s.IdentityMarks[0].At.Format(time.RFC3339) != at(1) || s.IdentityMarks[1].At.Format(time.RFC3339) != at(4) || s.IdentityMarks[0].RemoteKey != RemoteKey("claude", "one\x00org") {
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
	canonical := CanonicalHome(home)
	want := map[string]int64{"gateway@" + canonical: 100, "anthropic@" + canonical: 200, "internal@" + canonical: 300}
	if len(got) != len(want) {
		t.Fatalf("got=%#v", got)
	}
	for key, fresh := range want {
		if got[key] != fresh {
			t.Errorf("%s=%d want %d; sessions=%+v", key, got[key], fresh, rep.Accounts[0].Sessions)
		}
	}
}

func TestIdentityReviewRegressions(t *testing.T) {
	t.Run("ClaudeOwner", func(t *testing.T) {
		home := t.TempDir()
		{
			path := filepath.Join(home, "projects/-work-demo/c.jsonl")
			writeFile(t, path, `{"type":"user","sessionId":"c","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:01:00Z","accountUuid":"A","organizationUuid":"org","message":{"content":"prompt"}}`, `{"type":"assistant","sessionId":"c","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:02:00Z","message":{"model":"m","id":"m2","usage":{"input_tokens":100,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}}}`)
			mtime := testNow.Add(-1 * time.Minute)
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
		s := Read(Config{Homes: map[string][]string{Claude: {home}}}, testNow, demoRoots, nil).Accounts[0].Sessions
		var count int
		var fresh int64
		for _, v := range s {
			if turns := v.Turns(testNow.Add(-span), testNow); turns != nil {
				count += turns.Owner.Turns
				fresh += turns.Owner.Fresh()
			}
		}
		if count != 1 || fresh != 100 {
			t.Fatalf("owner turns=%d fresh=%d, want 1 and 100", count, fresh)
		}
	})
	// Staff gate regression: the newer fork opens a turn before its parent is indexed.
	t.Run("PiOwner", func(t *testing.T) {
		home := t.TempDir()
		dir := filepath.Join(home, "agent/sessions/--work-demo--")
		parent := filepath.Join(dir, "parent.jsonl")
		fork := filepath.Join(dir, "fork.jsonl")
		writeFile(t, parent, `{"type":"session","id":"parent","version":3,"cwd":"/work/demo"}`)
		writeFile(t, fork,
			fmt.Sprintf(`{"type":"session","id":"fork","version":3,"cwd":"/work/demo","parentSession":%q}`, parent),
			`{"type":"message","id":"prompt","timestamp":"2026-10-22T11:01:00Z","message":{"role":"user","content":"please check"}}`,
			`{"type":"message","id":"a","timestamp":"2026-10-22T11:02:00Z","message":{"role":"assistant","provider":"Gateway","model":"m","usage":{"input":100}}}`)
		if err := os.Chtimes(parent, testNow.Add(-time.Minute), testNow.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(fork, testNow, testNow); err != nil {
			t.Fatal(err)
		}
		sessions := Read(Config{Homes: map[string][]string{Pi: {home}}}, testNow, demoRoots, nil).Accounts[0].Sessions
		if len(sessions) != 1 || sessions[0].ID != "fork" {
			t.Fatalf("fork prompt and spend did not join the same session: %+v", sessions)
		}
		turns := sessions[0].Turns(testNow.Add(-span), testNow)
		if turns == nil || turns.Owner.Turns != 1 || turns.Owner.Fresh() != 100 {
			t.Fatalf("fork turns = %+v, want one 100-token owner turn", turns)
		}
	})
	t.Run("PiContent", func(t *testing.T) {
		home := t.TempDir()
		{
			path := filepath.Join(home, "agent/sessions/--work-demo--/p.jsonl")
			writeFile(t, path, `{"type":"session","id":"p","version":3,"cwd":"/work/demo"}`, `{"type":"message","id":"a","timestamp":"2026-10-22T11:02:00Z","message":{"role":"assistant","provider":"Gateway","model":"m","usage":{"input":100,"output":0,"cacheRead":0,"cacheWrite":0},"content":[{"type":"text","text":"model_change"}]}}`)
			mtime := testNow.Add(-1 * time.Minute)
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
		s := Read(Config{Homes: map[string][]string{Pi: {home}}}, testNow, demoRoots, nil).Accounts[0].Sessions
		var n int64
		for _, v := range s {
			c, _ := v.Totals(testNow.Add(-span), testNow)
			n += c.Fresh()
		}
		if n != 100 {
			t.Fatalf("fresh=%d want 100", n)
		}
	})
	t.Run("CodexChild", func(t *testing.T) {
		home := t.TempDir()
		{
			path := filepath.Join(home, "sessions/2026/10/22/rollout-2026-10-22T11-00-00-aaa.jsonl")
			writeFile(t, path, `{"type":"session_meta","payload":{"id":"aaa","cwd":"/work/demo","cli_version":"0.163.0","creator_account_id":"A","source":"cli"}}`, `{"timestamp":"2026-10-22T11:01:00Z","type":"token_usage_record","payload":{"thread_id":"aaa","session_id":"aaa","turn_id":"turn-aaa","response_id":"response-aaa","model":"gpt-6.2-sol","usage":{"input_tokens":100,"cached_input_tokens":0,"output_tokens":0,"total_tokens":100}}}`)
			mtime := testNow.Add(-1 * time.Minute)
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
		{
			path := filepath.Join(home, "sessions/2026/10/22/rollout-2026-10-22T11-00-00-zzz.jsonl")
			writeFile(t, path, `{"type":"session_meta","payload":{"id":"zzz","cwd":"/work/demo","cli_version":"0.163.0","creator_account_id":"B","source":{"subagent":{"thread_spawn":{"parent_thread_id":"aaa"}}}}}`, `{"timestamp":"2026-10-22T11:02:00Z","type":"token_usage_record","payload":{"thread_id":"zzz","session_id":"zzz","turn_id":"turn-zzz","response_id":"response-zzz","model":"different-model","usage":{"input_tokens":200,"cached_input_tokens":0,"output_tokens":0,"total_tokens":200}}}`)
			mtime := testNow.Add(-2 * time.Minute)
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
		report := Read(Config{Homes: map[string][]string{Codex: {home}}}, testNow, demoRoots, nil)
		s := report.Accounts[0].Sessions
		key := func(k string) string { return RemoteKey("codex", k) }
		by := map[string]int64{}
		for _, v := range s {
			c, _ := v.Totals(testNow.Add(-span), testNow)
			by[v.RemoteKey] += c.Fresh()
		}
		if by[key("A")] != 100 || by[key("B")] != 200 {
			t.Fatalf("parent A=%d child B=%d, want 100/200", by[key("A")], by[key("B")])
		}
		// The child's different model is excluded from root model transitions.
		observations := report.ModelObservations(Mapping{SessionRef{Harness: Codex, ID: "aaa"}: {Session: "team", Handle: "worker"}})
		if len(observations) != 1 || observations[0].Model != "gpt-6.2-sol" {
			t.Fatalf("child thread polluted root model history: %#v", observations)
		}
	})
	t.Run("ClaudeSwitchBack", func(t *testing.T) {
		home := t.TempDir()
		{
			path := filepath.Join(home, "projects/-work-demo/c.jsonl")
			writeFile(t, path, `{"type":"user","sessionId":"c","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:01:00Z","accountUuid":"A","organizationUuid":"org","message":{"content":[{"type":"tool_result","tool_use_id":"t"}]}}`, `{"type":"assistant","sessionId":"c","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:02:00Z","message":{"model":"m","id":"m2","usage":{"input_tokens":100,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}}}`, `{"type":"user","sessionId":"c","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:03:00Z","accountUuid":"B","organizationUuid":"org","message":{"content":[{"type":"tool_result","tool_use_id":"t"}]}}`, `{"type":"assistant","sessionId":"c","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:04:00Z","message":{"model":"m","id":"m4","usage":{"input_tokens":200,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}}}`, `{"type":"user","sessionId":"c","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:05:00Z","accountUuid":"A","organizationUuid":"org","message":{"content":[{"type":"tool_result","tool_use_id":"t"}]}}`, `{"type":"assistant","sessionId":"c","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:06:00Z","message":{"model":"m","id":"m6","usage":{"input_tokens":300,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}}}`)
			mtime := testNow.Add(-1 * time.Minute)
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
		s := Read(Config{Homes: map[string][]string{Claude: {home}}}, testNow, demoRoots, nil).Accounts[0].Sessions
		key := RemoteKey("claude", "A\x00org")
		var latest IdentityMark
		for _, v := range s {
			for _, m := range v.IdentityMarks {
				if m.At.After(latest.At) {
					latest = m
				}
			}
		}
		if latest.RemoteKey != key || latest.At.Minute() != 5 {
			t.Fatalf("last mark at minute %d is A=%t, want minute 5 A=true", latest.At.Minute(), latest.RemoteKey == key)
		}
	})
	t.Run("ClaudeCopy", func(t *testing.T) {
		home := t.TempDir()
		{
			path := filepath.Join(home, "projects/-work-demo/c.jsonl")
			writeFile(t, path, `{"type":"user","sessionId":"c","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:01:00Z","accountUuid":"A","organizationUuid":"org","message":{"content":[{"type":"tool_result","tool_use_id":"t"}]}}`, `{"type":"assistant","sessionId":"c","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:02:00Z","requestId":"req","message":{"model":"m","id":"req","usage":{"input_tokens":100,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}}}`)
			mtime := testNow.Add(-1 * time.Minute)
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
		{
			path := filepath.Join(home, "projects/-work-demo/copy.jsonl")
			// Staff gate regression: a later copy under another login updates only the request value.
			writeFile(t, path, `{"type":"user","sessionId":"copy","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:02:30Z","accountUuid":"B","organizationUuid":"org","message":{"content":"copy"}}`, `{"type":"assistant","sessionId":"copy","cwd":"/work/demo","version":"2.1.300","timestamp":"2026-10-22T11:03:00Z","requestId":"req","message":{"model":"m","id":"req","usage":{"input_tokens":105,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":0}}}`)
			mtime := testNow.Add(-2 * time.Minute)
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
		s := Read(Config{Homes: map[string][]string{Claude: {home}}}, testNow, demoRoots, nil).Accounts[0].Sessions
		key := RemoteKey("claude", "A\x00org")
		var own, un int64
		for _, v := range s {
			c, _ := v.Totals(testNow.Add(-span), testNow)
			if v.RemoteKey == key {
				own += c.Fresh()
			} else {
				un += c.Fresh()
			}
		}
		if own != 105 || un != 0 {
			t.Fatalf("original login=%d other accounts=%d want 105/0", own, un)
		}
	})
}

func TestClaudeSubagentDoesNotReplaceIdentityFile(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	parent := filepath.Join(home, "projects/-work/session.jsonl")
	child := filepath.Join(home, "projects/-work/session/subagents/agent-one.jsonl")
	writeFile(t, parent, claudeUserRow("login", "org", "2026-12-06T11:50:00Z")+"\n"+claudeUsageRow("parent", "2026-12-06T11:51:00Z", 100))
	tool := `{"type":"user","sessionId":"session","cwd":"/work","accountUuid":"child-login","organizationUuid":"org","version":"2.1.267","timestamp":"2026-12-06T11:53:00Z","isSidechain":true,"message":{"content":[{"type":"tool_result","tool_use_id":"t"}]}}`
	writeFile(t, child, tool)
	for _, p := range []string{parent, child} {
		if err := os.Chtimes(p, now, now); err != nil {
			t.Fatal(err)
		}
	}
	sessions := Read(Config{Homes: map[string][]string{Claude: {home}}}, now, []string{"/work"}, nil).Accounts[0].Sessions
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want one", len(sessions))
	}
	for _, s := range sessions {
		// Staff gate regression: the parent path must carry only observations from its own file.
		if len(s.IdentityMarks) != 1 || s.IdentityMarks[0].RemoteKey != RemoteKey("claude", "login\x00org") {
			t.Fatalf("parent marks = %+v", s.IdentityMarks)
		}
		if s.FilePath != filepath.Clean(parent) {
			t.Fatalf("FilePath=%q want parent %q", s.FilePath, parent)
		}
	}
}

// agent-message-queue-fo8i: workflow children belong to the same parent once.
func TestClaudeWorkflowSubagentCountsExactlyOnce(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	dir := filepath.Join(home, "projects", "-work", "session")
	paths := []string{
		filepath.Join(home, "projects", "-work", "session.jsonl"),
		filepath.Join(dir, "subagents", "agent-direct.jsonl"),
		filepath.Join(dir, "subagents", "workflows", "review", "agent-workflow.jsonl"),
	}
	for i, path := range paths {
		writeFile(t, path, claudeUserRow("login", "org", "2026-12-06T11:50:00Z"), claudeUsageRow("response-"+strconv.Itoa(i), "2026-12-06T11:51:00Z", int64(10*(i+1))))
		if err := os.Chtimes(path, now, now); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{Homes: map[string][]string{Claude: {home}}}
	reader := &Reader{claude: map[string]transcript[claudeFile]{}}
	clock := func() time.Time { return now.Add(2 * time.Second) }
	for pass := 0; pass < 2; pass++ {
		a := readWithCheckpoints(cfg, now, []string{"/work"}, nil, clock, reader).Accounts[0]
		if a.Read != 3 || a.Files != 3 || len(a.Sessions) != 1 || a.Sessions[0].ID != "session" {
			t.Fatalf("pass %d read %d/%d files, sessions %+v", pass, a.Read, a.Files, a.Sessions)
		}
		counts, _ := a.Sessions[0].Totals(now.Add(-span), now)
		if counts.In != 60 {
			t.Fatalf("pass %d input = %d, want parent+direct+workflow = 60", pass, counts.In)
		}
	}

	t.Run("spent listing budget keeps partial reason", func(t *testing.T) {
		t0, started := time.Now(), false
		b := &budget{deadline: t0, bytes: 1 << 20, clock: func() time.Time {
			if started {
				return t0.Add(time.Hour)
			}
			started = true
			return t0
		}}
		files, incomplete := sessionFiles(Claude, home, time.Time{}, func(string) bool { return false }, b)
		if len(files) != 0 || !incomplete {
			t.Fatalf("spent listing returned %d files, incomplete %v", len(files), incomplete)
		}
	})
}

// agent-message-queue-jx7u: a child names its parent session, never its own owner.
func TestClaudeSubagentInheritsParentAccount(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	parent := filepath.Join(home, "projects/-work/session.jsonl")
	writeFile(t, parent,
		`{"type":"session-owner","sessionId":"session","accountUuid":"a","organizationUuid":"org"}`,
		claudeUsageRow("parent-a", "2026-12-06T11:50:00Z", 100),
		claudeUserRow("b", "org", "2026-12-06T11:52:00Z"),
		claudeUsageRow("parent-b", "2026-12-06T11:54:00Z", 100))
	child := `{"type":"assistant","sessionId":"session","cwd":"/work","agentId":"subagent","parentUuid":"parent-0","timestamp":"2026-12-06T%s:00Z","version":"2.1.267","message":{"id":"%s","model":"claude-opus-4-8","usage":{"input_tokens":%d}}}`
	writeFile(t, filepath.Join(home, "projects/-work/session/subagents/agent-one.jsonl"),
		fmt.Sprintf(child, "11:49", "child-pre", 20),
		fmt.Sprintf(child, "11:51", "child-a", 40),
		fmt.Sprintf(child, "11:53", "child-b", 80))
	writeFile(t, filepath.Join(home, "projects/-work/elsewhere/subagents/agent-two.jsonl"),
		fmt.Sprintf(strings.Replace(child, `"sessionId":"session"`, `"sessionId":"missing"`, 1), "11:51", "child-unattributed", 160))
	for _, path := range []string{parent,
		filepath.Join(home, "projects/-work/session/subagents/agent-one.jsonl"),
		filepath.Join(home, "projects/-work/elsewhere/subagents/agent-two.jsonl"),
	} {
		if err := os.Chtimes(path, now, now); err != nil {
			t.Fatal(err)
		}
	}
	rep := Read(Config{Homes: map[string][]string{Claude: {home}}, BudgetWall: time.Second}, now, []string{"/work"}, nil)
	if rep.Accounts[0].Read != 3 {
		t.Fatalf("read = %d, want all three files", rep.Accounts[0].Read)
	}
	got := make(map[string]int64)
	for _, a := range rep.Accounts {
		for _, s := range a.Sessions {
			c, _ := s.Totals(now.Add(-span), now)
			got[s.AccountKey] += c.Fresh()
		}
	}
	one := "anthropic:" + RemoteKey("claude", "a\x00org")[:8]
	two := "anthropic:" + RemoteKey("claude", "b\x00org")[:8]
	residual := "anthropic@" + CanonicalHome(home) + "#unattributed"
	want := map[string]int64{one: 140, two: 180, residual: 180}
	if len(got) != len(want) {
		t.Fatalf("account totals = %#v, want %#v; accounts = %+v", got, want, rep.Accounts)
	}
	for key, fresh := range want {
		if got[key] != fresh {
			t.Errorf("account %s fresh = %d, want %d", key, got[key], fresh)
		}
	}
	// The parent and subagent report different models in this fixture. Child
	// rows cannot become model-transition evidence for the parent.
	observations := rep.ModelObservations(Mapping{SessionRef{Harness: Claude, ID: "session"}: {Session: "team", Handle: "worker"}})
	if len(observations) != 1 || observations[0].ConversationID != "session" {
		t.Fatalf("subagent model rows polluted the parent's model history: %#v", observations)
	}
}

// Staff gate regression: splitting one native turn by provider lost the
// second response, then lost catalog cost when both responses were retained.
func TestPiTurnIncludesPricedAndUnpricedProviders(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "agent/sessions/--work-demo--/p.jsonl")
	writeFile(t, path,
		`{"type":"session","id":"p","version":3,"cwd":"/work/demo"}`,
		`{"type":"message","id":"prompt","timestamp":"2026-10-22T11:00:00Z","message":{"role":"user","content":"check"}}`,
		`{"type":"message","id":"a","timestamp":"2026-10-22T11:01:00Z","message":{"role":"assistant","provider":"first","model":"known","usage":{"input":100}}}`,
		`{"type":"message","id":"b","timestamp":"2026-10-22T11:02:00Z","message":{"role":"assistant","provider":"second","model":"unknown","usage":{"input":200}}}`)
	if err := os.Chtimes(path, testNow, testNow); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Homes: map[string][]string{Pi: {home}}, Prices: Prices{Models: []Price{{Match: "known", Rates: Rates{Input: 2}}}}}
	a := Read(cfg, testNow, demoRoots, nil).Accounts[0]
	if len(a.Sessions) != 2 || a.Unresolved != 0 {
		t.Fatalf("sessions=%d unresolved=%d", len(a.Sessions), a.Unresolved)
	}
	spend := map[string]int64{}
	var owner TurnClass
	for _, s := range a.Sessions {
		c, _ := s.Totals(testNow.Add(-span), testNow)
		spend[s.Provider] = c.Fresh()
		if !s.HasPrompts() {
			t.Fatalf("provider %s marked unmeasured", s.Provider)
		}
		if turns := s.Turns(testNow.Add(-span), testNow); turns != nil {
			owner.Turns += turns.Owner.Turns
			owner.Counts = Add(owner.Counts, turns.Owner.Counts)
		}
	}
	if spend["first"] != 100 || spend["second"] != 200 || owner.Turns != 1 || owner.Fresh() != 300 || owner.Cost == nil || *owner.Cost != 0.0002 || owner.Unpriced != 200 {
		t.Fatalf("provider spend=%v owner=%+v", spend, owner)
	}
}
