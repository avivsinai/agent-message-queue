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

func readHomePage(m Model) homePage {
	now := m.GeneratedAt
	inbox := buildInboxPage(m.Inbox, now)
	owned := make(map[string]OwnerItem, len(m.Inbox.Items))
	for _, item := range m.Inbox.Items {
		owned[inboxAnchor(item.ID)] = item
	}
	page := homePage{}
	for i, item := range inbox.Items {
		if i == homeNeedsLimit {
			break
		}
		page.Needs = append(page.Needs, homeItem{
			Target: item.ID, Title: item.Title, Summary: item.Summary,
			Kind: homeKindWord(owned[item.ID]), From: item.From, Age: item.Age, Blocking: item.Blocking,
		})
	}
	if more := inbox.Count - len(page.Needs); more > 0 {
		page.NeedsMore = strconv.Itoa(more) + " more in Inbox"
	}
	addDecided := func(items []pageDecided, kind string) {
		for _, item := range items {
			if len(page.Decided) == homeDecidedLimit {
				break
			}
			page.Decided = append(page.Decided, homeItem{
				Target: item.ID, Title: item.Title, Summary: item.Chose,
				Kind: kind, From: item.From, Age: item.Age,
			})
		}
	}
	addDecided(inbox.DecidedAway, "Decided while you were away")
	addDecided(inbox.Decided, "Decided without you")
	if more := len(m.Inbox.Decided) - len(page.Decided); more > 0 {
		page.DecidedMore = strconv.Itoa(more) + " more in Inbox"
	}
	for _, stage := range m.Flow {
		page.Flow = append(page.Flow, homeStage{Title: stage.Title, Count: len(stage.CardIDs) + stage.Omitted})
	}
	if !m.Stale {
		page.Floor = buildFloorPage(m, now, m.FlowCards()).Counts
	}
	return page
}

// homeKindWord is the released kind word of --view home. The Inbox card
// says the same kind in sentence case.
func homeKindWord(item OwnerItem) string {
	switch {
	case item.Bead != "":
		return "bead " + clean(item.Bead)
	case item.toolApprovalID != "":
		return "tool approval"
	}
	return kindWord(clean(item.Kind), false)
}

func writeHome(b *strings.Builder, m Model) {
	page := readHomePage(m)
	b.WriteString("\n== Home ==\n")
	writeItems := func(label string, items []homeItem, more string) {
		b.WriteString(label + ":\n")
		if len(items) == 0 {
			b.WriteString("  none\n")
		}
		for _, item := range items {
			b.WriteString("  " + item.Title)
			var details []string
			if item.Kind != label {
				details = append(details, item.Kind)
			}
			if item.From != "" {
				details = append(details, "from "+item.From)
			}
			if item.Age != "" {
				details = append(details, item.Age)
			}
			if len(details) != 0 {
				b.WriteString(" (" + strings.Join(details, ", ") + ")")
			}
			b.WriteByte('\n')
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
	if len(page.Flow) == 0 {
		b.WriteString("  none\n")
	}
	for _, stage := range page.Flow {
		fmt.Fprintf(b, "  %s: %d\n", stage.Title, stage.Count)
	}
	b.WriteString("Fleet:\n")
	if len(page.Floor) == 0 {
		switch {
		case m.Stale:
			b.WriteString("  stale snapshot: see Floor for last-known evidence\n")
		case !homeFleetEvidenceCurrent(m):
			b.WriteString("  unavailable: see Floor and Sources\n")
		default:
			b.WriteString("  none\n")
		}
	}
	for _, state := range page.Floor {
		b.WriteString("  " + state.Text + "\n")
	}
}

// homeFleetEvidenceCurrent distinguishes a successfully measured empty
// roster from one not established by this publication.
func homeFleetEvidenceCurrent(m Model) bool {
	if m.Stale {
		return false
	}
	for _, source := range m.Sources {
		if source.Name == "amq" && source.Status == StatusOK && !source.ReadFailed && !source.Partial && !source.ObservedAt.IsZero() {
			return true
		}
	}
	return false
}

type homeDecidedRecord struct {
	DecidedRecord
	// ReplyDisposition names a linked owner reply in the published
	// messages, not a delivery receipt or a hydrated reply body.
	ReplyDisposition string `json:"reply_disposition"`
}

func homeDecision(record DecidedRecord) homeDecidedRecord {
	disposition := "not_recorded"
	if record.replyKey != "" {
		disposition = "recorded"
	}
	record.Replied = ""
	return homeDecidedRecord{DecidedRecord: record, ReplyDisposition: disposition}
}

type homeFields struct {
	Needs        []OwnerItem         `json:"needs"`
	NeedsTotal   int                 `json:"needs_total"`
	Decided      []homeDecidedRecord `json:"decided"`
	DecidedTotal int                 `json:"decided_total"`
	Flow         []homeFlowField     `json:"flow"`
	Floor        []homeFloorField    `json:"floor"`
}

type homeFlowField struct {
	ID    Stage  `json:"id"`
	Title string `json:"title"`
	Count int    `json:"count"`
}

type homeFloorField struct {
	State StationState `json:"state"`
	Count int          `json:"count"`
}

// Home's JSON face selects bounded machine records. The presentation rows
// on homePage retain their ages, glyphs, and links for HTML and text.
func homeViewFields(m Model) map[string]any {
	needsCount := min(homeNeedsLimit, len(m.Inbox.Items))
	needs := make([]OwnerItem, 0, needsCount)
	needs = append(needs, m.Inbox.Items[:needsCount]...)
	decidedCount := min(homeDecidedLimit, len(m.Inbox.Decided))
	decided := make([]homeDecidedRecord, 0, decidedCount)
	for _, record := range m.Inbox.Decided[:decidedCount] {
		decided = append(decided, homeDecision(record))
	}
	flow := make([]homeFlowField, 0, len(m.Flow))
	for _, stage := range m.Flow {
		flow = append(flow, homeFlowField{ID: stage.ID, Title: stage.Title, Count: len(stage.CardIDs) + stage.Omitted})
	}
	floor := make([]homeFloorField, 0)
	if !m.Stale {
		counts := map[StationState]int{}
		for _, station := range m.Stations {
			counts[station.State]++
		}
		for _, state := range StationStates {
			if counts[state] != 0 {
				floor = append(floor, homeFloorField{State: state, Count: counts[state]})
			}
		}
	}
	return map[string]any{"home": homeFields{
		Needs: needs, NeedsTotal: len(m.Inbox.Items),
		Decided: decided, DecidedTotal: len(m.Inbox.Decided),
		Flow: flow, Floor: floor,
	}}
}
