package board

import (
	"sort"
	"strings"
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
	UpdatedAt  time.Time
	Link       string
}

func (r WorkDoneRow) HasFinishedAt() bool { return !r.FinishedAt.IsZero() }
func (r WorkDoneRow) HasUpdatedAt() bool  { return !r.UpdatedAt.IsZero() }
func (r WorkDoneRow) FinishedText() string {
	return clockWords(r.FinishedAt)
}
func (r WorkDoneRow) UpdatedText() string {
	return clockWords(r.UpdatedAt)
}
func (r WorkDoneRow) TeamLink() string {
	if r.Session == "" {
		return ""
	}
	return "#" + teamSessionID(r.Session)
}

// buildWorkDone projects historical cards by finish time, then last update,
// newest first. ID ascending breaks ties. Missing times remain zero.
func buildWorkDone(m Model) []WorkDoneRow {
	rows := make([]WorkDoneRow, 0, len(m.Historical))
	for _, card := range m.Historical {
		finished, finishedAt := workDoneFinished(card)
		row := WorkDoneRow{
			ID:         card.ID,
			Title:      card.Title,
			State:      card.HistoryStatus,
			Finished:   finished,
			FinishedAt: finishedAt,
			UpdatedAt:  card.UpdatedAt,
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
		a, b := rows[i], rows[j]
		at, bt := a.FinishedAt, b.FinishedAt
		if at.IsZero() {
			at = a.UpdatedAt
		}
		if bt.IsZero() {
			bt = b.UpdatedAt
		}
		if !at.Equal(bt) {
			return at.After(bt)
		}
		return a.ID < b.ID
	})
	return rows
}

func workDoneFinished(card Card) (string, time.Time) {
	switch {
	case card.Cancelled || card.HistoryStatus == "owner-cancelled":
		return "Cancelled", time.Time{}
	case card.HistoryStatus == "not reported":
		return "No longer tracked", time.Time{}
	case card.HistoryStatus == "completed":
		if len(card.Items) > 0 {
			// Published same_work forge links join a card only inside Flow's shipped
			// window, so an older card can miss an open PR and still read Shipped.
			stage, finishedAt, ok := flowStage(card.Items[0], card.Items[1:], time.Time{})
			if ok && stage == StageShipped {
				return "Shipped", finishedAt
			}
		}
		return "Done", time.Time{}
	}
	state := strings.TrimPrefix(card.HistoryStatus, "recorded ")
	if state == "" {
		return "State not recorded", time.Time{}
	}
	return "Last recorded: " + state, time.Time{}
}

func workDoneLink(card Card) string {
	for _, item := range card.Items {
		if item.Ref.String() == card.ID {
			if link := workDoneItemLink(item); link != "" {
				return link
			}
		}
	}
	for _, item := range card.Items {
		if item.Ref.String() != card.ID {
			if link := workDoneItemLink(item); link != "" {
				return link
			}
		}
	}
	return ""
}

func workDoneItemLink(item Item) string {
	for _, evidence := range item.Evidence {
		if link := httpsOnly(evidence.URL); link != "" {
			return link
		}
	}
	return ""
}
