package usage

import (
	"fmt"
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
		got := Read(Config{Homes: map[string][]string{Codex: {home}}}, testNow, demoRoots, nil).Accounts[0].LimitObservations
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
}

// agent-message-queue-zada: an accepted supplemental recorded file belongs
// to its containing configured home regardless of configuration order.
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
		if count != 1 {
			t.Errorf("recorded supplemental file appears %d times, want 1", count)
		}
	}
}
