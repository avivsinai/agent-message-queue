package usage

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	topusage "github.com/avivsinai/agent-message-queue/usage"
)

// agent-message-queue-zada: transcript limits must remain with the login
// whose native read owns them, including a rejection read before a switch.
func TestLoginLimitObservationsStayWithTheirOwner(t *testing.T) {
	t.Run("Codex credits", func(t *testing.T) {
		home := t.TempDir()
		header := func(id, login string) string {
			return fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/work/demo","cli_version":"0.163.0","creator_account_id":%q,"model_provider":"openai","source":"cli"}}`, id, login)
		}
		for _, fixture := range []struct {
			id, login, at, balance string
		}{
			{"one", "A", "11:50", "2"},
			{"two", "B", "11:58", "7"},
		} {
			path := filepath.Join(home, "sessions", "2026", "10", "22", "rollout-2026-10-22T10-00-00-"+fixture.id+".jsonl")
			writeFile(t, path, header(fixture.id, fixture.login),
				fmt.Sprintf(`{"timestamp":"2026-10-22T%s:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":0,"output_tokens":0,"total_tokens":100}},"rate_limits":{"credits":{"balance":%q}}}}`, fixture.at, fixture.balance))
		}
		clearPath := filepath.Join(home, "sessions", "2026", "10", "22", "rollout-2026-10-22T11-00-00-clear.jsonl")
		writeFile(t, clearPath, header("clear", "A"),
			`{"timestamp":"2026-10-22T11:59:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"rate_limit_reached_type":"primary"}}}`,
			`{"timestamp":"2026-10-22T12:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{}}}`)
		got := Read(Config{Homes: map[string][]string{Codex: {home}}}, testNow, demoRoots, nil).Accounts[0].LimitObservations
		var reached []LimitObservation
		for _, observation := range got {
			if observation.Limit.Kind == "reached" && observation.RemoteKey == topusage.RemoteKey(Codex, "A") {
				reached = append(reached, observation)
			}
		}
		if len(reached) != 1 || !reached[0].Cleared || !reached[0].Limit.AsOf.Equal(testNow) {
			t.Errorf("newer rate-limit report did not replace the reached value: %+v", reached)
		}

		// Staff gate: checkpointed per-file evidence does not grow with
		// the number of repeated observations of the same owner.
		home = t.TempDir()
		path := filepath.Join(home, "sessions/2026/10/22/rollout-clear.jsonl")
		lines := []string{header("clear", "A")}
		row := func(at time.Time, rates string) string {
			return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":%s}}`, at.Format(time.RFC3339), rates)
		}
		for i := 0; i < 1000; i++ {
			lines = append(lines, row(testNow.Add(time.Duration(i-2001)*time.Second), `{"credits":{"balance":"7"}}`))
		}
		writeFile(t, path, lines...)
		var reader Reader
		cfg := Config{Homes: map[string][]string{Codex: {home}}}
		initial := reader.Read(cfg, testNow, demoRoots, nil)
		old := reader.codex[path]
		// Retained allocation must be bounded too, not just visible length:
		// slicing or truncating a 3000-element backing array is not enough.
		if old.next == 0 || initial.Accounts[0].LimitObservations == nil || len(old.facts.limitObservations) != 3 || cap(old.facts.limitObservations) > 4 {
			t.Fatalf("checkpoint did not bound retained per-file observations: len=%d cap=%d next=%d prefix=%d", len(old.facts.limitObservations), cap(old.facts.limitObservations), old.next, old.prefixBytes)
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintln(f, row(testNow.Add(-time.Second), `{"credits":{"balance":"7"},"rate_limit_reached_type":"primary"}`)); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		warm := reader.Read(cfg, testNow, demoRoots, nil)
		fresh := Read(cfg, testNow, demoRoots, nil)
		if !reflect.DeepEqual(warm, fresh) {
			t.Fatalf("appended checkpoint evidence differs from fresh read: warm=%+v fresh=%+v", warm, fresh)
		}
		var balance, hasAppendedReached bool
		for _, observation := range warm.Accounts[0].LimitObservations {
			balance = balance || observation.Limit.Kind == "credits" && observation.Limit.Balance == "7"
			hasAppendedReached = hasAppendedReached || observation.Limit.Kind == "reached" && observation.Limit.Name == "primary"
		}
		if !balance || !hasAppendedReached {
			t.Fatalf("warm read lost appended credit or reached evidence: %+v", warm.Accounts[0].LimitObservations)
		}
		if next := reader.codex[path]; len(next.facts.limitObservations) > 3 || next.prefixBytes < old.next {
			t.Errorf("checkpointed observations grew or suffix reuse failed: %d -> %d, prefix %d -> %d", len(old.facts.limitObservations), len(next.facts.limitObservations), old.next, next.prefixBytes)
		}
		for _, tc := range []struct {
			remote  string
			balance string
		}{
			{topusage.RemoteKey(Codex, "A"), "2"}, {topusage.RemoteKey(Codex, "B"), "7"},
		} {
			found := false
			for _, observation := range got {
				if observation.RemoteKey == tc.remote && observation.Limit.Kind == "credits" && observation.Limit.Balance == tc.balance {
					found = true
				}
			}
			if !found {
				t.Errorf("missing login observation for remote=%q balance=%s: %+v", tc.remote, tc.balance, got)
			}
		}
	})

	t.Run("Claude rejection before a later owner", func(t *testing.T) {
		now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
		home := t.TempDir()
		path := filepath.Join(home, "projects", "-work", "switch.jsonl")
		one := RemoteKey(Claude, "one\x00org")
		two := RemoteKey(Claude, "two\x00org")
		rejection := `{"type":"assistant","version":"2.1.267","timestamp":"2026-12-06T11:55:00Z","sessionId":"session","cwd":"/work","quotaLimits":{"status":"rejected","resetsAt":1796547600,"rateLimitType":"seven_day"},"message":{"id":"reject","model":"claude-sonnet-4-5","usage":{"input_tokens":1}}}`
		rows := claudeUserRow("one", "org", "2026-12-06T11:50:00Z") + "\n" + rejection + "\n" + claudeUserRow("two", "org", "2026-12-06T11:58:00Z") + "\n"
		writeFile(t, path, rows)
		got := Read(Config{Homes: map[string][]string{Claude: {home}}}, now, []string{"/work"}, nil).Accounts[0].LimitObservations
		found := false
		for _, observation := range got {
			if observation.Limit.Kind == "reached" {
				found = found || observation.RemoteKey == one
				if observation.RemoteKey != one {
					t.Errorf("rejection attributed to later-owner %q instead of time-owner %q: %v", two, one, observation)
				}
			}
		}
		if !found {
			t.Errorf("no rejection evidence for time-owner %q: %+v", one, got)
		}
	})
}

// agent-message-queue-zada: one ownerless unread file leaves every account
// split out of the home's totals incomplete without changing physical counts.
func TestUnreadFileMarksHomeCoveragePartialForEveryAccount(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "agent", "sessions", "--work-demo--", "one.jsonl"),
		`{"type":"session","version":3,"id":"one","cwd":"/work/demo"}`,
		`{"type":"message","id":"one-response","timestamp":"2026-10-22T11:00:00Z","message":{"role":"assistant","provider":"aa","model":"m","usage":{"input":100}}}`)
	writeFile(t, filepath.Join(home, "agent", "sessions", "--work-demo--", "two.jsonl"),
		`{"type":"session","version":4,"id":"unknown-owner","cwd":"/work/demo"}`,
		`{"type":"message","id":"unread","timestamp":"2026-10-22T11:01:00Z","message":{"role":"assistant","provider":"bb","model":"m","usage":{"input":100}}}`)
	writeFile(t, filepath.Join(home, "agent", "sessions", "--work-demo--", "three.jsonl"),
		`{"type":"session","version":3,"id":"three","cwd":"/work/demo"}`,
		`{"type":"message","id":"three-response","timestamp":"2026-10-22T11:02:00Z","message":{"role":"assistant","provider":"cc","model":"m","usage":{"input":100}}}`)
	acct := Read(Config{Homes: map[string][]string{Pi: {home}}}, testNow, demoRoots, nil).Accounts[0]
	if acct.Files != 3 || acct.Read != 2 || acct.Unverified != 1 || acct.Unlisted {
		t.Fatalf("physical listing/read counters changed: %+v", acct)
	}
	if !acct.CoveragePartial || !acct.Partial() {
		t.Errorf("unowned listed file did not mark every home partition partial: %+v", acct)
	}
	for _, session := range acct.Sessions {
		if session.CoveragePartial {
			t.Errorf("positive named sessions owe a separate evidence gap: %+v", session)
		}
	}

	// Finding 4, staff gate: a positively attributed pricing gap is scoped
	// to that owner; it does not add an unowned home-wide evidence gap.
	home = t.TempDir()
	for i, tokens := range []int{300000, 100} {
		id := fmt.Sprintf("owner%d", i)
		writeFile(t, filepath.Join(home, "sessions/2026/10/22/rollout-"+id+".jsonl"),
			fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/work/demo","cli_version":"0.163.0","creator_account_id":%q,"model_provider":"openai","source":"cli"}}`, id, id),
			`{"type":"turn_context","payload":{"turn_id":"turn","model":"m"}}`,
			fmt.Sprintf(`{"timestamp":"2026-10-22T11:00:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"total_tokens":%d}}}}`, tokens, tokens))
	}
	prices := Prices{Models: []Price{{Match: "m", OverPromptTokens: 200000, Over: &Rates{Input: 2}, Rates: Rates{Input: 1}}}}
	acct = Read(Config{Homes: map[string][]string{Codex: {home}}, Prices: prices}, testNow, demoRoots, nil).Accounts[0]
	if acct.Files != 2 || acct.Read != 2 || acct.Unresolved != 1 || len(acct.Sessions) != 2 {
		t.Fatalf("scoped pricing fixture mismatches physical evidence: %+v", acct)
	}
	if acct.CoveragePartial {
		t.Error("positively scoped unresolved price was copied onto the home")
	}
	for _, session := range acct.Sessions {
		unresolved := session.RemoteKey == RemoteKey(Codex, "owner0")
		if session.CoveragePartial != unresolved {
			t.Errorf("owner session partial=%t, want %t", session.CoveragePartial, unresolved)
		}
	}
}

// agent-message-queue-zada: an accepted supplemental recorded file belongs
// to its containing configured home regardless of configuration order.
// Finding 1, staff gate: contain different recorded paths without counting
// one physical transcript repeatedly, or creating an unused fallback home.
func TestRecordedFileKeepsContainingHomeAcrossHomeOrder(t *testing.T) {
	home1, home2 := CanonicalHome(t.TempDir()), CanonicalHome(t.TempDir())
	recorded := filepath.Join(home2, "custom", "recorded.jsonl")
	writeFile(t, recorded,
		`{"type":"session","version":3,"id":"supplemental","cwd":"/work/demo"}`,
		`{"type":"message","id":"response","timestamp":"2026-10-22T11:58:00Z","message":{"role":"assistant","provider":"gateway","model":"m","usage":{"input":100}}}`)
	want := AccountKey(Pi, "", home2, "")
	reader := &Reader{claude: map[string]transcript[claudeFile]{}, codex: map[string]transcript[codexFile]{}, pi: map[string]transcript[piFileRead]{}}
	for _, order := range [][]string{{home1, home2}, {home2, home1}} {
		cfg := Config{Homes: map[string][]string{Pi: order}, SessionFiles: map[string][]string{Pi: {recorded}}, BudgetWall: time.Second}
		clock := func() time.Time { return time.Now().Add(2 * time.Second) }
		cold := read(cfg, testNow, demoRoots, nil, clock)
		warm := readWithCheckpoints(cfg, testNow, demoRoots, nil, clock, reader)
		frozen := readWithCheckpoints(cfg, testNow, demoRoots, nil, clock, reader)
		if !reflect.DeepEqual(warm, cold) || !reflect.DeepEqual(frozen, cold) {
			t.Fatalf("cold/warm/frozen differ:\ncold %#v\nwarm %#v\nfrozen %#v", cold, warm, frozen)
		}
		count := 0
		for _, acct := range cold.Accounts {
			for _, session := range acct.Sessions {
				if session.ID == "supplemental" {
					count++
					if acct.Key != want {
						t.Errorf("recorded supplemental file belongs to %q, want %q", acct.Key, want)
					}
				}
			}
		}
		if len(cold.Accounts) != 2 || count != 1 {
			t.Errorf("recorded supplemental file appears %d times across %d accounts, want 1/2", count, len(cold.Accounts))
		}
	}
	listed := filepath.Join(home1, "agent/sessions/--work-demo--/listed.jsonl")
	writeFile(t, listed,
		`{"type":"session","version":3,"id":"listed","cwd":"/work/demo"}`,
		`{"type":"message","id":"listed-response","timestamp":"2026-10-22T11:58:00Z","message":{"role":"assistant","provider":"gateway","model":"m","usage":{"input":100}}}`)
	alias := filepath.Join(home2, "alias.jsonl")
	if err := os.Link(listed, alias); err != nil {
		t.Fatal(err)
	}
	report := Read(Config{Homes: map[string][]string{Pi: {home1, home2}}, SessionFiles: map[string][]string{Pi: {alias}}}, testNow, demoRoots, nil)
	files := 0
	var input int64
	for _, account := range report.Accounts {
		if account.Home == "" {
			t.Errorf("physical alias created an unused independent source: %q", account.Key)
		}
		files += account.Files
		for _, session := range account.Sessions {
			counts, _ := session.Totals(testNow.Add(-span), testNow)
			input += counts.In
		}
	}
	if files != 1 || input != 100 {
		t.Errorf("recorded physical alias counted Files=%d input=%d, want 1/100", files, input)
	}
}
