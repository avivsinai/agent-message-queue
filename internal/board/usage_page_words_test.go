package board

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// usagePageText is the visible text of the rendered Usage view: tags,
// attribute values and the embedded model are not shown to the owner.
func usagePageText(t *testing.T, model Model) (html, text string) {
	t.Helper()
	html = viewHTML(t, renderCompleteUsagePage(t, model), `<section class="view view-cost"`)
	text = regexp.MustCompile(`<[^>]*>`).ReplaceAllString(html, " ")
	return html, strings.Join(strings.Fields(text), " ")
}

// The Usage page of a fresh machine, built by
// the production readers over empty Claude, Codex, Pi and Gemini homes while
// the history is still read. Every word on it is a plain word: provider
// names, no raw keys, no reader jargon, no ISO date, and the big total is a
// dash beside one sentence.
func TestUsagePageSpeaksPlainWordsOnAFreshMachine(t *testing.T) {
	now := time.Date(2026, 12, 23, 2, 17, 0, 0, time.UTC)
	root := t.TempDir()
	homes := map[string][]string{}
	for _, harness := range []string{usage.Claude, usage.Codex, usage.Pi, usage.Agy} {
		home := filepath.Join(root, "."+harness)
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		homes[harness] = []string{home}
	}
	cfg := usage.DefaultConfig(root)
	cfg.Homes = homes
	cfg.Prices.AsOf = "2026-12-08"
	report := usage.Read(cfg, now, []string{"/work/demo"}, nil)
	if len(report.Accounts) < 4 {
		t.Fatalf("the readers made %d accounts from 4 homes", len(report.Accounts))
	}
	model := WithUsage(Model{labelKey: testLabelKey, Config: DefaultConfig(), GeneratedAt: now, UsageState: "ready"}, report, nil)
	model = WithMachineHistoryStatus(model, true, false)
	html, text := usagePageText(t, model)

	// A history that is still being read prints no stand-in for its total.
	if strings.Contains(html, `class="usage-big"`) || strings.Contains(text, "—") || strings.Contains(text, "machine total") {
		t.Errorf("the page prints a stand-in for the machine total: %s", text)
	}
	for _, name := range []string{"Anthropic", "OpenAI", "Pi", "Gemini", "List prices as of Dec 8."} {
		if !strings.Contains(text, name) {
			t.Errorf("the Usage page lacks %q: %s", name, text)
		}
	}
	for _, word := range []string{"Reading history", "local-history", "status line not wired", "terminal", "pre-limit", "limit unknown",
		"records no plan limits", "rate limit report", "unavailable is never zero", "inactive", "Prices as of unknown", "· not billed ·"} {
		if strings.Contains(text, word) {
			t.Errorf("the Usage page shows the internal words %q: %s", word, text)
		}
	}
	if raw := regexp.MustCompile(`\b(agy|anthropic|openai|pi|codex|claude)\b`).FindAllString(text, -1); len(raw) > 0 {
		t.Errorf("the Usage page shows raw provider keys %q: %s", raw, text)
	}
	if iso := regexp.MustCompile(`\d{4}-\d{2}-\d{2}`).FindAllString(text, -1); len(iso) > 0 {
		t.Errorf("the Usage page shows ISO dates %q", iso)
	}
	if strings.Count(text, "List prices as of") != 1 {
		t.Errorf("the Usage page has %d prices sentences, want one: %s", strings.Count(text, "List prices as of"), text)
	}
}

// A project whose agents have used no tokens shows one left-aligned block
// that names the next step, not two headed groups that are both empty.
func TestUsagePageWithNoSpendIsOneEmptyBlock(t *testing.T) {
	html := renderClarityPage(t, Model{Usage: &UsageView{Fleet: []Usage{{Window: usage.Window7d}}}})
	cost := viewHTML(t, html, `<section class="view view-cost"`)
	if strings.Count(cost, `class="empty"`) != 1 || !strings.Contains(cost, `<div class="empty"><h2>No spend is recorded for an agent in this snapshot.</h2><p>An agent and its model show here`) {
		t.Errorf("Usage with no spend is not one empty block with its next step:\n%s", cost)
	}
	if strings.Contains(cost, "By agent") || strings.Contains(cost, "By model") {
		t.Error("Usage with no spend shows an empty group heading")
	}
}
