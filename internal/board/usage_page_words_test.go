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
	covered := ModelsWindow{Covered: true}
	for _, tc := range []struct {
		name   string
		fleet  Usage
		models ModelsReport
		// section says the Models section is on the page; visible is a
		// sentence that the page shows outside every fold.
		section bool
		visible string
	}{
		// The one block says it once: a complete model history with nothing
		// in it adds no second empty line.
		{name: "nothing to report", fleet: Usage{Window: usage.Window7d}, models: ModelsReport{Window: covered}},
		// Review of the Usage page: the section also vanished with these
		// facts, which only it shows.
		{name: "model history not covered", fleet: Usage{Window: usage.Window7d}, section: true, visible: "Some model history is missing."},
		{name: "a task without attribution", fleet: Usage{Window: usage.Window7d}, models: ModelsReport{Window: covered, Unattributed: &ModelUnattributed{DeliveredTasks: 1}}, section: true, visible: "No attributed model rows in this window."},
		{name: "a note", fleet: Usage{Window: usage.Window7d}, models: ModelsReport{Window: covered, Notes: []string{"One task is in no model row."}}, section: true, visible: "One task is in no model row."},
		// Review of the Usage page: a partial read with no row said "No
		// spend is recorded" with its lower-bound sentence inside a closed fold.
		{name: "partial read", fleet: Usage{Window: usage.Window7d, Partial: true}, models: ModelsReport{Window: covered}, visible: "Lower bounds: this snapshot did not read every session file."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			html := renderClarityPage(t, Model{Usage: &UsageView{Fleet: []Usage{tc.fleet}}, Models: &tc.models})
			cost := viewHTML(t, html, `<section class="view view-cost"`)
			if got := strings.Contains(cost, `id="usage-models"`); got != tc.section {
				t.Errorf("Models section on the page = %v, want %v:\n%s", got, tc.section, cost)
			}
			if !strings.Contains(withoutFolds(cost), tc.visible) {
				t.Errorf("Usage with no spend does not show %q outside a fold:\n%s", tc.visible, cost)
			}
			if strings.Count(cost, `class="empty"`) != 1 || !strings.Contains(cost, `<div class="empty"><h2>No spend is recorded for an agent in this snapshot.</h2><p>An agent and its model show here`) {
				t.Errorf("Usage with no spend is not one empty block with its next step:\n%s", cost)
			}
			if strings.Contains(cost, "By agent") || strings.Contains(cost, "By model") {
				t.Error("Usage with no spend shows an empty group heading")
			}
		})
	}
}

// withoutFolds removes each details element from a view, so what is left is
// what the page shows before the owner opens a fold.
func withoutFolds(view string) string {
	for {
		start := strings.Index(view, "<details")
		if start < 0 {
			return view
		}
		end := strings.Index(view[start:], "</details>")
		if end < 0 {
			return view[:start]
		}
		view = view[:start] + view[start+end+len("</details>"):]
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
	resets := now.Add(2 * time.Hour)
	view := &UsageView{
		Fleet: rows, FleetModels: models, PricesAsOf: "2026-12-08",
		FleetByKind: []FleetKind{{Kind: usage.KindUnknown, Usage: rows, Models: models}},
		Accounts: []AccountUsage{
			{Key: "anthropic@/home/owner/.claude", Provider: "anthropic", Harness: usage.Claude, Partial: true, Models: models, Workers: []WorkerUsage{{Session: "checkout", Handle: "checkout-lead", Usage: rows}}},
			{Key: "openrouter@/home/owner/.pi", Provider: "openrouter", Harness: usage.Pi, Kind: usage.KindUnknown},
			{Key: "openai@/home/owner/.codex", Provider: "openai", Harness: usage.Codex, Limits: []usage.Limit{{Kind: "reached", Name: "five_hour", ResetsAt: &resets, AsOf: now.Add(-time.Minute)}}},
		},
	}
	html := renderClarityPage(t, Model{GeneratedAt: now, Usage: view})
	page := viewHTML(t, html, `<section class="view view-cost"`)
	// Review of the Usage page: an account whose only reading is a limit that
	// it reached was listed last, in the layout of an account with no reading.
	if first := strings.Index(page, `<div class="usage-limit`); !strings.HasPrefix(page[first:], `<div class="usage-limit">`) || !strings.Contains(page[first:first+400], `<div class="usage-limit-text alert">`) {
		t.Errorf("the account that reached its limit does not lead the card with a reading: %s", page[first:first+400])
	}
	// Review of the Usage page: these sentences make the lead figure a lower
	// bound, and they were inside the closed "About these figures".
	for _, lowerBound := range []string{
		"Lower bounds: this snapshot did not read every Claude session file.",
		"288.0K tokens of a model with no price are not counted.",
	} {
		if !strings.Contains(withoutFolds(page), lowerBound) {
			t.Errorf("Usage does not show %q outside a fold", lowerBound)
		}
	}
	// Review of the Usage page: with two billing kinds in the fleet, the
	// model rows of one kind lost its name.
	twoKinds := *view
	twoKinds.FleetByKind = []FleetKind{{Kind: usage.KindMetered, Usage: rows, Models: models}, {Kind: usage.KindSubscription, Usage: rows}}
	if row := `data-usage-model><th scope="row">demo-large<span class="cell-sub">Claude · metered</span></th>`; !strings.Contains(renderClarityPage(t, Model{GeneratedAt: now, Usage: &twoKinds}), row) {
		t.Errorf("a model row of a fleet with two billing kinds lacks %s", row)
	}
	for _, want := range []string{
		`data-usage-seat><th scope="row">checkout-lead<span class="cell-sub">checkout · Claude</span></th>`,
		`data-label="Cost, 7 d">$2.50<span class="cell-sub">288.0K tokens have no price</span><span class="cell-sub">or more: some files not read</span></td>`,
		`data-usage-model><th scope="row">demo-large<span class="cell-sub">Claude</span></th>`,
		// Review of the Usage page: a fold with no id closed at each new
		// snapshot. page.js keeps the state of an .item-details with an id.
		`<details class="usage-disclosure usage-details item-details" id="usage-cache"><summary>Context and cache by agent</summary>`,
		`<th scope="col">Agent</th><th scope="col" class="r">Context</th><th scope="col" class="r">Cache reads, 5 h</th><th scope="col" class="r">Cache writes, 7 d</th>`,
		`data-label="Context">813.0K<span class="cell-sub">2 min ago</span></td>`,
		`data-label="Cache reads, 5 h">90.0%</td>`,
		`data-label="Cache writes, 7 d">1.9M<span class="cell-sub">kept 5 min: 1.2M ($4.50)</span><span class="cell-sub">kept 1 h: 700.0K ($4.20)</span><span class="cell-sub">or more: some files not read</span></td>`,
		`<details class="usage-disclosure item-details" id="usage-about"><summary>About these figures</summary>`,
		`<div class="usage-limit is-plain">`,
		// The setting key of an account with no billing kind is text to read,
		// with the home as its public label, and its button copies it.
		`<span class="usage-row-label">OpenRouter<code class="usage-setting">usage.accounts[openrouter@container:992c198f0029]</code></span><button type="button" class="btn small copy" data-command="usage.accounts[openrouter@container:992c198f0029]" data-copy-text aria-label="Copy the setting key of OpenRouter">Copy</button>`,
		`<div class="usage-limit-who">OpenRouter</div>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("Usage page lacks %s", want)
		}
	}
	// Review of the Usage page of a project with billing kinds: a window with
	// no token printed "$0.00" or three zero counts, the token line of the
	// Unknown kind ran into "no price", and a cell of an internal agent
	// printed the names of both windows.
	free := 0.
	idle := Usage{Window: usage.Window5h, Label: "last 5 h"}
	used := Usage{Window: usage.Window7d, Label: "last 7 d", Fresh: 1_100_000, CacheRead: 22_400_000, Out: 310_000}
	gift := used
	gift.Window, gift.Label, gift.CostUSD, gift.CostKind = usage.Window5h, "last 5 h", &free, usage.ListPrice
	// Each row has its own slice: sumUsage adds into its first argument.
	quiet := func() []Usage { return []Usage{idle, used} }
	internal, metered := sumUsage(quiet(), quiet()), []Usage{gift, used}
	kinds := &UsageView{
		Fleet: sumUsage(sumUsage(sumUsage(nil, internal), quiet()), metered),
		FleetByKind: []FleetKind{
			{Kind: usage.KindMetered, Usage: metered, Models: []ModelUsage{{Model: "spare-model", Harness: usage.Codex, Usage: []Usage{{Window: usage.Window7d, Label: "last 7 d"}}}}},
			{Kind: usage.KindInternal, Usage: internal}, {Kind: usage.KindUnknown, Usage: quiet()},
		},
		Accounts: []AccountUsage{
			{Key: "private@/home/owner/.pi", Provider: "private", Harness: usage.Pi, Kind: usage.KindInternal, Active: true, Other: quiet(), OtherSessions: 1, Workers: []WorkerUsage{{Session: "search", Handle: "search-coder", Usage: quiet()}}},
			{Key: "openrouter@/home/owner/.pi", Provider: "openrouter", Harness: usage.Pi, Kind: usage.KindUnknown, Active: true, Workers: []WorkerUsage{{Session: "docs", Handle: "docs-coder", Usage: quiet()}}},
			{Key: "openai@/home/owner/.codex", Provider: "openai", Harness: usage.Codex, Kind: usage.KindMetered, Active: true, Workers: []WorkerUsage{{Session: "checkout", Handle: "checkout-coder", Usage: metered}}},
		},
	}
	// One space stands for each run of white space between two cells.
	page = strings.Join(strings.Fields(viewHTML(t, renderClarityPage(t, Model{GeneratedAt: now, Usage: kinds}), `<section class="view view-cost"`)), " ")
	const tokens, both, noUse = "1.1M fresh, 22.4M cached, 310.0K output", "2.2M fresh, 44.8M cached, 620.0K output", `<span class="usage-idle">no use</span>`
	for want, times := range map[string]int{
		// The billing-kind table: the internal row, and the Unknown row with
		// its token line on a line of its own.
		`<th scope="row">Internal</th> <td class="usage-num">` + noUse + `</td><td class="usage-num">` + both + ` tokens</td>`:                                 1,
		`<th scope="row">Unknown</th> <td class="usage-num">` + noUse + `</td><td class="usage-num">no price<span class="cell-sub">` + tokens + `</span></td>`: 1,
		// By agent: the internal agent and the other sessions of its account
		// print the tokens of the column's window only.
		`data-label="Cost, 5 h">` + noUse + `</td> <td class="r" data-label="Cost, 7 d">` + tokens + ` tokens</td>`: 2,
		// The agent of the Unknown kind has no use in 5 h too. Tokens at a
		// price of zero keep their "$0.00".
		`data-label="Cost, 5 h">` + noUse + `</td>`: 3,
		`data-label="Cost, 5 h">$0.00</td>`:         1,
		`<div class="usage-limit-text">Internal tokens · last 5 h: no use · last 7 d: ` + both + ` tokens</div>`: 1,
		// By model: a model with no use has no line of zero tokens.
		`<td class="r" data-label="Tokens"></td> <td class="r" data-label="Cost">` + noUse + `</td>`: 1,
	} {
		if got := strings.Count(page, want); got != times {
			t.Errorf("Usage page with billing kinds has %d of %s, want %d", got, want, times)
		}
	}
}
