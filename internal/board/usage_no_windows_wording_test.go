package board

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
)

const wantClaudeNoWindowNumbers = "No 5-hour or weekly limits were reported for this account. Some Claude accounts report no numbers even when the status line is connected."

// Regression: a wired no-numbers reading must not add rewiring advice.
func TestClaudeNoWindowNumbersUsesNeutralTextAndHTML(t *testing.T) {
	checkClaudeNoWindowWording(t, usage.Limit{
		Kind: "unknown", Source: "claude-statusline", Reason: "windows not reported by the harness",
	})
}

// Regression: the previously saved relay-off reason needs the same neutral
// rendering; wiring is not proved by its absence of window numbers.
func TestClaudeSavedRelayOffReasonUsesNeutralTextAndHTML(t *testing.T) {
	checkClaudeNoWindowWording(t, usage.Limit{Kind: "unknown", Source: "none", Reason: usage.ClaudeRelayOff})
}

func checkClaudeNoWindowWording(t *testing.T, limit usage.Limit) {
	t.Helper()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	account := usage.Account{Key: "claude:one", Harness: usage.Claude, RemoteKey: "person", Limits: []usage.Limit{limit}}
	if got := limitsLine(account.Limits, now, usage.Claude); got != wantClaudeNoWindowNumbers {
		t.Fatalf("text = %q; want %q", got, wantClaudeNoWindowNumbers)
	}
	view := WithUsage(Model{GeneratedAt: now}, usage.Report{Now: now, Accounts: []usage.Account{account}}, nil).Usage
	pages := accountLimitPages(view, now)
	if len(pages) != 1 || len(pages[0].Lines) != 1 || pages[0].Lines[0].Text != wantClaudeNoWindowNumbers {
		t.Fatalf("HTML lines = %+v; want only %q", pages, wantClaudeNoWindowNumbers)
	}
}

// Regression for issue 3402: a valid status line with no limit numbers was
// dropped, so the board could not tell it from a login that never reported.
func TestClaudeReportWithoutNumbersIsNamedForItsLoginOnly(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	home := filepath.Join(root, "claude")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := func(login string) string { return filepath.Join(home, "projects", "work", login+".jsonl") }
	record := func(login, fields string) {
		t.Helper()
		if err := usagecache.RecordClaudeStatusline([]byte(fmt.Sprintf(`{"transcript_path":%q,%s}`, transcript(login), fields))); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	var sessions []usage.Session
	for _, login := range []string{"empty", "object", "invalid", "waiting"} {
		sessions = append(sessions, usage.Session{Harness: usage.Claude, Provider: "anthropic", RemoteKey: login, FilePath: transcript(login),
			IdentityMarks: []usage.IdentityMark{{RemoteKey: login, At: start.Add(-time.Hour)}}})
	}
	// faces returns one login's text line and its line on the page.
	faces := func(login string, now time.Time) (string, string) {
		t.Helper()
		store, err := usagecache.Open()
		if err != nil {
			t.Fatal(err)
		}
		r, err := store.LoadFacts()
		if err != nil {
			t.Fatal(err)
		}
		rep := WithPlanLimits(testLabelKey, usage.Report{Now: now, Accounts: []usage.Account{{Harness: usage.Claude, Provider: "anthropic", Home: home, Sessions: sessions}}}, r, now)
		for _, a := range rep.Accounts {
			if a.RemoteKey != login {
				continue
			}
			// The board publishes the public view, so both faces read that one.
			view := publicUsageView(testLabelKey, WithUsage(Model{GeneratedAt: now}, usage.Report{Now: now, Accounts: []usage.Account{a}}, nil).Usage)
			pages := accountLimitPages(view, now)
			if len(pages) != 1 || len(pages[0].Lines) != 1 {
				t.Fatalf("page of %s = %+v; want one line", login, pages)
			}
			return limitsLine(view.Accounts[0].Limits, now, usage.Claude), pages[0].Lines[0].Text
		}
		t.Fatalf("no account for %s: %+v", login, rep.Accounts)
		return "", ""
	}

	// Claude omits rate_limits for an account without limit numbers, and for
	// every account until the session has its first API response.
	const noNumbers = `"context_window":{"current_usage":{"input_tokens":1}}`
	record("empty", noNumbers)
	record("object", `"rate_limits":{}`)
	record("invalid", `"rate_limits":{"five_hour":{"used_percentage":150}},`+noNumbers)
	record("waiting", `"context_window":{"current_usage":null}`)
	sentence := func(at time.Time) string {
		return "Claude has reported for this account without 5-hour or weekly limit numbers since " + at.Format("Jan 2 15:04") + ". The status line is connected. Some Claude accounts report no numbers."
	}
	for _, login := range []string{"empty", "object"} {
		if text, page := faces(login, time.Now()); text != page || text != sentence(start) && text != sentence(time.Now()) {
			t.Errorf("%s: text = %q, HTML = %q; want %q", login, text, page, sentence(start))
		}
	}
	for _, login := range []string{"invalid", "waiting"} {
		if text, page := faces(login, time.Now()); text != wantClaudeNoWindowNumbers || page != wantClaudeNoWindowNumbers {
			t.Errorf("%s: text = %q, HTML = %q; want %q", login, text, page, wantClaudeNoWindowNumbers)
		}
	}
	if text, page := faces("empty", time.Now().Add(LimitsStaleAfter+time.Minute)); text != wantClaudeNoWindowNumbers || page != wantClaudeNoWindowNumbers {
		t.Errorf("expired report: text = %q, HTML = %q; want %q", text, page, wantClaudeNoWindowNumbers)
	}

	record("empty", fmt.Sprintf(`"rate_limits":{"five_hour":{"used_percentage":40,"resets_at":%d}}`, start.Add(time.Hour).Unix()))
	record("empty", noNumbers)
	if text, page := faces("empty", time.Now()); !strings.Contains(text, "5 h 60% left") || !strings.Contains(page, "5 h 60% left") {
		t.Errorf("empty report hid a valid window: text = %q, HTML = %q", text, page)
	}
}
