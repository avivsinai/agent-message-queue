package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// The builder rule: the page template is executed, not just parsed, on the
// shapes that once grew without a render — a partial cost row, a limit
// account with its Details home path, and a limit reached now. Any
// template error fails the test.
func TestWriteHTMLExecutesEveryGrowingShape(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cost := 1.25
	fleet := []Usage{
		{Window: usage.Window5h, Fresh: 10, CostUSD: &cost, CostKind: usage.ListPrice, Partial: true},
		{Window: usage.Window7d, Fresh: 20, CostUSD: &cost, CostKind: usage.ListPrice, Partial: true},
	}
	resets := now.Add(2 * time.Hour)
	s := requestSnapshot()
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
	// Owner rule: no path or config key on a page. The account is its provider.
	if strings.Contains(html, "usage-key") || strings.Contains(html, "claude:~/.claude") || strings.Contains(html, "usage-limit-who\">claude (~") || !strings.Contains(html, `<div class="usage-limit-who">Anthropic`) {
		t.Error("the limit account shows its key or home path, or lost its provider name")
	}
	if !strings.Contains(html, "5 h limit reached") {
		t.Error("the reached-now limit line is missing from the page")
	}
}
