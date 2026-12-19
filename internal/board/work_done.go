package board

import (
	"sort"
	"time"
)

// WorkDoneRow is one finished task on Work > Done.
type WorkDoneRow struct {
	ID         string
	Title      string
	Session    string
	Owner      string
	State      string
	Finished   string
	FinishedAt time.Time
	Link       string
}

// BuildWorkDone projects historical cards newest first, with ID ascending
// as the tie-break. A zero update time sorts last and remains unknown.
func BuildWorkDone(m Model) []WorkDoneRow {
	rows := make([]WorkDoneRow, 0, len(m.Historical))
	for _, card := range m.Historical {
		row := WorkDoneRow{
			ID:         card.ID,
			Title:      card.Title,
			State:      card.HistoryStatus,
			Finished:   workDoneFinished(card),
			FinishedAt: card.UpdatedAt,
			Link:       workDoneLink(card),
		}
		if len(card.Owners) > 0 {
			owner := card.Owners[0]
			row.Session = owner.Session
			row.Owner = owner.Display
			if row.Owner == "" {
				row.Owner = owner.Handle
			}
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if !rows[i].FinishedAt.Equal(rows[j].FinishedAt) {
			return rows[i].FinishedAt.After(rows[j].FinishedAt)
		}
		return rows[i].ID < rows[j].ID
	})
	return rows
}

func workDoneFinished(card Card) string {
	switch {
	case card.Cancelled || card.HistoryStatus == "owner-cancelled":
		return "Cancelled"
	case card.HistoryStatus == "not reported":
		return "No longer tracked"
	case card.HistoryStatus == "completed":
		return "Shipped"
	default:
		return ""
	}
}

func workDoneLink(card Card) string {
	for _, item := range card.Items {
		for _, evidence := range item.Evidence {
			if link := httpsOnly(evidence.URL); link != "" {
				return link
			}
		}
	}
	return ""
}
