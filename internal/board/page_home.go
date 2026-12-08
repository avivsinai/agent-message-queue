package board

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	homeNeedsLimit   = 4
	homeDecidedLimit = 2
)

type homePage struct {
	Needs       []homeItem  `json:"needs"`
	NeedsMore   string      `json:"needs_more,omitempty"`
	Decided     []homeItem  `json:"decided"`
	DecidedMore string      `json:"decided_more,omitempty"`
	Flow        []homeStage `json:"flow"`
	Floor       []pageCount `json:"floor"`
}

type homeItem struct {
	Target   string `json:"target"`
	Title    string `json:"title"`
	Summary  string `json:"summary,omitempty"`
	Kind     string `json:"kind"`
	From     string `json:"from,omitempty"`
	Age      string `json:"age,omitempty"`
	Blocking bool   `json:"blocking,omitempty"`
}

type homeStage struct {
	Title string `json:"title"`
	Count int    `json:"count"`
}

func homeViewPage(p *pageData, m Model) any {
	m.Stale = p.Stale
	return readHomePage(m)
}

func readHomePage(m Model) homePage {
	now := m.GeneratedAt
	inbox := buildInboxPage(m.Inbox, now)
	page := homePage{}
	for i, item := range inbox.Items {
		if i == homeNeedsLimit {
			break
		}
		page.Needs = append(page.Needs, homeItem{
			Target: item.ID, Title: item.Title, Summary: item.Summary,
			Kind: item.Kind, From: item.From, Age: item.Age, Blocking: item.Blocking,
		})
	}
	if more := inbox.Count - len(page.Needs); more > 0 {
		page.NeedsMore = strconv.Itoa(more) + " more in Inbox"
	}
	for i, item := range inbox.Decided {
		if i == homeDecidedLimit {
			break
		}
		page.Decided = append(page.Decided, homeItem{
			Target: item.ID, Title: item.Title, Summary: item.Chose,
			Kind: "Decided without you", From: item.From, Age: item.Age,
		})
	}
	if more := len(m.Inbox.Decided) - len(page.Decided); more > 0 {
		page.DecidedMore = strconv.Itoa(more) + " more in Inbox"
	}
	for _, stage := range m.Flow {
		page.Flow = append(page.Flow, homeStage{Title: stage.Title, Count: len(stage.CardIDs) + stage.Omitted})
	}
	if !m.Stale {
		page.Floor = buildFloorPage(m, now).Counts
	}
	return page
}

func writeHome(b *strings.Builder, m Model) {
	page := readHomePage(m)
	b.WriteString("\n== Home ==\n")
	writeItems := func(label string, items []homeItem, more string) {
		b.WriteString(label + ":\n")
		for _, item := range items {
			fmt.Fprintf(b, "  %s (%s", item.Title, item.Kind)
			if item.From != "" {
				b.WriteString(", from " + item.From)
			}
			if item.Age != "" {
				b.WriteString(", " + item.Age)
			}
			b.WriteString(")\n")
			if item.Summary != "" {
				b.WriteString("    " + item.Summary + "\n")
			}
		}
		if more != "" {
			b.WriteString("  " + more + "\n")
		}
	}
	writeItems("Needs you", page.Needs, page.NeedsMore)
	writeItems("Decided without you", page.Decided, page.DecidedMore)
	b.WriteString("Work:\n")
	for _, stage := range page.Flow {
		fmt.Fprintf(b, "  %s: %d\n", stage.Title, stage.Count)
	}
	b.WriteString("Fleet:\n")
	for _, state := range page.Floor {
		b.WriteString("  " + state.Text + "\n")
	}
}

func homeViewFields(m Model) map[string]any {
	return map[string]any{"home": readHomePage(m)}
}
