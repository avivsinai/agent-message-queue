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

	// A history that is still being read says so in one sentence, with no stand-in for its total.
	if !strings.Contains(html, `<p class="usage-total-line"><span class="usage-total-text">Reading the usage history. The machine total shows when the first read ends.</span></p>`) || strings.Contains(html, `class="usage-big"`) || strings.Contains(text, "—") {
		t.Errorf("the page does not say that the history is still being read, or prints a stand-in for the total: %s", text)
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
	html := renderClarityPage(t, Model{Usage: &UsageView{Fleet: []Usage{{Window: usage.Window7d}}}, Models: &ModelsReport{}})
	cost := viewHTML(t, html, `<section class="view view-cost"`)
	// The one block says it once: the model outcomes add no second empty line.
	if strings.Contains(cost, "No model activity") || strings.Contains(cost, `id="usage-models"`) {
		t.Errorf("Usage with no spend says twice that it has nothing to show:\n%s", cost)
	}
	if strings.Count(cost, `class="empty"`) != 1 || !strings.Contains(cost, `<div class="empty"><h2>No spend is recorded for an agent in this snapshot.</h2><p>An agent and its model show here`) {
		t.Errorf("Usage with no spend is not one empty block with its next step:\n%s", cost)
	}
	if strings.Contains(cost, "By agent") || strings.Contains(cost, "By model") {
		t.Error("Usage with no spend shows an empty group heading")
	}
}

// A row of By agent and By model is a name, one muted line and one figure in
// each cell. What qualifies a figure is a muted line under it; context and
// cache readings and the sentences on how figures are counted are folded.
func TestUsageRowsShowOneFigureAndFoldTheRest(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cost, short, long := 2.5, 4.5, 4.2
	five := Usage{Window: usage.Window5h, Fresh: 1000, CacheRead: 9000, CostUSD: &cost, CostKind: usage.ListPrice, Unpriced: 288000, Partial: true, LastContextTokens: 813000, LastAt: now.Add(-2 * time.Minute)}
	seven := five
	seven.Window, seven.CacheWrite = usage.Window7d, 1900000
	seven.CacheWrite5m, seven.CacheWrite5mListPriceUSD, seven.CacheWrite1h, seven.CacheWrite1hListPriceUSD = 1200000, &short, 700000, &long
	rows := []Usage{five, seven}
	models := []ModelUsage{{Model: "demo-large", Harness: usage.Claude, Usage: rows}}
	html := renderClarityPage(t, Model{GeneratedAt: now, Usage: &UsageView{
		Fleet: rows, FleetModels: models, PricesAsOf: "2026-12-08",
		FleetByKind: []FleetKind{{Kind: usage.KindUnknown, Usage: rows, Models: models}},
		Accounts: []AccountUsage{
			{Key: "anthropic@/home/owner/.claude", Provider: "anthropic", Harness: usage.Claude, Partial: true, Models: models, Workers: []WorkerUsage{{Session: "checkout", Handle: "checkout-lead", Usage: rows}}},
			{Key: "openrouter@/home/owner/.pi", Provider: "openrouter", Harness: usage.Pi},
		},
	}})
	page := viewHTML(t, html, `<section class="view view-cost"`)
	for _, want := range []string{
		`data-usage-seat><th scope="row">checkout-lead<span class="cell-sub">checkout · Claude</span></th>`,
		`data-label="Cost, 7 d">$2.50<span class="cell-sub">288.0K tokens have no price</span><span class="cell-sub">or more: some files not read</span></td>`,
		`data-usage-model><th scope="row">demo-large<span class="cell-sub">Claude</span></th>`,
		`<summary>Context and cache by agent</summary>`,
		`<th scope="col">Agent</th><th scope="col" class="r">Context</th><th scope="col" class="r">Cache reads, 5 h</th><th scope="col" class="r">Cache writes, 7 d</th>`,
		`data-label="Context">813.0K<span class="cell-sub">2 min ago</span></td>`,
		`data-label="Cache reads, 5 h">90.0%</td>`,
		`data-label="Cache writes, 7 d">1.9M<span class="cell-sub">kept 5 min: 1.2M ($4.50)</span><span class="cell-sub">kept 1 h: 700.0K ($4.20)</span><span class="cell-sub">or more: some files not read</span></td>`,
		`<summary>About these figures</summary>`,
		`<div class="usage-limit is-inactive is-plain">`,
		`<div class="usage-limit-who">OpenRouter <span`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("Usage page lacks %s", want)
		}
	}
}
