package board

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// The builder rule: the page template is executed, not just parsed, on the
// shapes that once grew without a render — a partial cost row, a limit
// account with its Details home path, a limit reached now, and one
// addressee with more requests than any bound holds. Any template error
// fails the test.
func TestWriteHTMLExecutesEveryGrowingShape(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cost := 1.25
	fleet := []Usage{
		{Window: usage.Window5h, Fresh: 10, CostUSD: &cost, CostKind: usage.ListPrice, Partial: true},
		{Window: usage.Window7d, Fresh: 20, CostUSD: &cost, CostKind: usage.ListPrice, Partial: true},
	}
	resets := now.Add(2 * time.Hour)
	var asks []Message
	for i := 0; i < 30; i++ {
		m := requestMessage("ask-many", "todo", "work", "lead", []string{"worker"}, "s1", requestNow.Add(-time.Duration(i+1)*time.Hour))
		m.ID = "ask-many-" + strconv.Itoa(i)
		m.Key = "/base/s1#ask-many-" + strconv.Itoa(i)
		asks = append(asks, m)
	}
	s := requestSnapshot(asks...)
	m := s.Project(DefaultConfig(), requestNow, "test")
	m.GeneratedAt = now
	m.Usage = &UsageView{
		Fleet:       fleet,
		FleetModels: []ModelUsage{{Model: "m", Harness: usage.Claude, Usage: fleet}},
		Accounts: []AccountUsage{{
			Key: "claude:~/.claude", Harness: usage.Claude, Partial: true, Detail: "claude ~/.claude",
			OtherSessions: 2,
			Limits:        []usage.Limit{{Kind: "reached", Name: "five_hour", ResetsAt: &resets, AsOf: now.Add(-time.Minute), Source: "transcript-rejection"}},
			Workers:       []WorkerUsage{{Session: "s1", Handle: "w", Usage: fleet}},
		}},
	}
	page := &strings.Builder{}
	if err := WriteHTML(page, m, "amq-board --html"); err != nil {
		t.Fatalf("WriteHTML failed on the grown shapes: %v", err)
	}
	html := page.String()
	if !strings.Contains(html, "or more") || !strings.Contains(html, "Lower bounds") {
		t.Error("the partial cost row lost its or-more mark or the lower-bounds note")
	}
	if !strings.Contains(html, `class="limit-detail"`) || !strings.Contains(html, "claude:~/.claude") {
		t.Error("the limit account's home path is not in its Details")
	}
	if !strings.Contains(html, "5 h limit reached") {
		t.Error("the reached-now limit line is missing from the page")
	}
	var groups int
	more := strings.Count(html, `class="request-more"`)
	for _, g := range buildRequestsPage(m, now).Groups {
		if len(g.Rows) > requestsShown || len(g.Rows)+len(g.MoreRows) > requestsShown+requestsDisclosed {
			t.Errorf("group %q shows %d+%d rows, want at most %d open and %d disclosed", g.ID, len(g.Rows), len(g.MoreRows), requestsShown, requestsDisclosed)
		}
		groups++
	}
	if more != 1 || groups != 1 {
		t.Errorf("request-more disclosures = %d, groups = %d, want one disclosure for the one addressee", more, groups)
	}
}
