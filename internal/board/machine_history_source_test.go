package board

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func renderCompleteUsagePage(t *testing.T, model Model) string {
	t.Helper()
	var page bytes.Buffer
	if err := WriteHTML(&page, model, "sync"); err != nil {
		t.Fatal(err)
	}
	return page.String()
}

// The lower board facts and retained machine history are different sources.
// One face keeps only its local-history model table and one limits card.
func TestUsagePageKeepsLocalHistoryAndProjectFactsDistinct(t *testing.T) {
	model, view := machineHistoryFixtureModel(t)
	cost := 0.62
	seven := Usage{Window: usage.Window7d, In: 15_000, CacheRead: 70_000, CacheWrite: 6_500, Out: 3_000, Fresh: 24_500,
		CostUSD: &cost, CostKind: usage.ListPrice, ListPriceUSD: &cost, ListPriceKind: usage.ListPrice}
	rows := []Usage{seven}
	models := []ModelUsage{{Model: "claude-sonnet-4-6", Harness: usage.Claude, Usage: rows}}
	model.Usage = &UsageView{Fleet: rows, FleetModels: models, PricesAsOf: "2026-12-08", Accounts: []AccountUsage{{
		Key: "generic", Harness: usage.Claude, Models: models,
		Workers: []WorkerUsage{{Session: "alpha", Handle: "red-seat", Usage: rows}},
	}}}
	model = WithMachineHistorySnapshot(model, &view)
	html := renderCompleteUsagePage(t, model)
	if got := strings.Count(html, pageProjectFactsNote(true, "this machine")); got != 1 {
		t.Fatalf("source note count = %d, want one", got)
	}
	if note := `<p class="note">` + pageProjectFactsNote(true, "this machine") + `</p>`; !strings.Contains(html, note) {
		t.Fatal("source note did not render as one text field")
	}
	// One total card holds the machine total, this project's figures and the account limits.
	for _, wanted := range []string{`class="usage-headline"`, `class="card usage-total"`, `class="usage-project"`} {
		if !strings.Contains(html, wanted) {
			t.Errorf("combined page lacks %s", wanted)
		}
	}
	if page := costViewPage(&pageData{}, model).(pageCost); !page.Machine.ShowTotals {
		t.Fatal("combined page retained a second project-facts model table")
	}
	if strings.Contains(html, `data-usage-model`) {
		t.Fatal("combined page still renders lower account-model rows")
	}
	if strings.Count(html, `class="card usage-total"`) != 1 || strings.Contains(html, "Plan limits</h2>") {
		t.Fatal("combined page repeats plan limits in a second card")
	}
	cardAt := strings.Index(html, `class="card usage-total"`)
	if cardAt < 0 {
		t.Fatal("combined page has no framed machine card")
	}
	for _, outside := range []string{`id="history-status"`, `id="history-projects"`, "Last update attempt:"} {
		at := strings.Index(html, outside)
		cardEnds := strings.Index(html[cardAt:], `class="usage-groups"`) + cardAt
		if cardEnds < cardAt || at < cardEnds {
			t.Errorf("%s must be below the framed machine card: card=%d end=%d detail=%d", outside, cardAt, cardEnds, at)
		}
	}
	var text strings.Builder
	writeUsage(&text, model)
	if strings.Count(text.String(), projectFactsSourceNote(true)) != 1 {
		t.Fatalf("text face did not identify the separate source: %s", text.String())
	}

	legacy := renderCompleteUsagePage(t, Model{GeneratedAt: model.GeneratedAt, Usage: model.Usage})
	if strings.Contains(legacy, pageProjectFactsNote(false, "")) || strings.Contains(legacy, `class="usage-project-source"`) || !strings.Contains(legacy, `class="usage-headline"`) {
		t.Fatal("source distinction changed the existing project-only Cost page")
	}
	if !strings.Contains(legacy, `<div class="usage-limit`) {
		t.Fatal("project-only Cost lost its account limits")
	}
}

// Reading and pending states must not hide usable account-facts models.
func TestUsagePageUsesAccountModelsWithoutLocalHistoryTotals(t *testing.T) {
	model, _ := machineHistoryFixtureModel(t)
	cost := 0.62
	rows := []Usage{{Window: usage.Window7d, CostUSD: &cost, CostKind: usage.ListPrice}}
	models := []ModelUsage{{Model: "claude-sonnet-4-6", Harness: usage.Claude, Usage: rows}}
	model.Usage = &UsageView{Fleet: rows, FleetModels: models, Accounts: []AccountUsage{{
		Key: "generic", Harness: usage.Claude, Models: models,
		Workers: []WorkerUsage{{Session: "alpha", Handle: "red-seat", Usage: rows}},
	}}}
	model = WithMachineHistoryStatus(model, true, false)
	html := renderCompleteUsagePage(t, model)
	page := costViewPage(&pageData{}, model).(pageCost)
	if page.Machine.ShowTotals || len(page.Models) != 1 {
		t.Fatalf("no local-history totals did not retain account-facts models: %+v", page.Models)
	}
	if !strings.Contains(html, pageProjectFactsNote(false, "")) {
		t.Fatal("account-facts fallback lacks its source note")
	}
	if got := strings.Count(html, `data-usage-model`); got != 1 {
		t.Fatalf("account-facts model rows = %d, want one", got)
	}
	if !strings.Contains(html, `data-usage-model`) {
		t.Fatal("account-facts fallback hides the model harness")
	}
	if strings.Count(html, `class="card usage-total"`) != 1 || strings.Contains(html, "Plan limits</h2>") {
		t.Fatal("no-local-history fallback repeats its limits card")
	}
	original, err := json.Marshal(model.Usage)
	if err != nil {
		t.Fatal(err)
	}
	_ = withoutProjectModelFacts(model.Usage)
	after, err := json.Marshal(model.Usage)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original, after) {
		t.Fatal("presentation filtering changed the source facts")
	}
}
