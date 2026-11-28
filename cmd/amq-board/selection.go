package main

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

const viewList = "inbox, flow, floor, cost, requests, sources, next"

var viewNames = strings.Split(viewList, ", ")

// writeSelection renders a question against the same projected publication as the full board.
func writeSelection(w io.Writer, m board.Model, view, task string, asJSON bool) error {
	if task == "" {
		if !asJSON {
			return board.WriteViewText(w, m, view)
		}
		out, err := viewFields(m, view)
		if err != nil {
			return err
		}
		return writeSelectionJSON(w, m, out)
	}

	id := task
	if canonical, ok := m.Redirects[task]; ok {
		id = canonical
	}
	card, ok := taskCard(m, id)
	if !ok {
		return exitcode.NotFoundError("task not found: %q", task)
	}
	if !asJSON {
		if id != task {
			if _, err := fmt.Fprintf(w, "Redirected %q to %q\n", task, id); err != nil {
				return err
			}
		}
		return board.WriteCardText(w, m, card)
	}
	out := map[string]any{"task": card}
	if id != task {
		out["redirected_from"] = task
	}
	return writeSelectionJSON(w, m, out)
}

func viewFields(m board.Model, view string) (map[string]any, error) {
	out := map[string]any{"view": view}
	switch view {
	case "inbox":
		out["inbox"] = m.Inbox
	case "floor":
		out["stations"], out["dormant_mailboxes"] = m.Stations, m.Dormant
	case "cost":
		if m.Usage != nil {
			out["usage"] = m.Usage
		}
	case "sources":
		out["sources"] = m.Sources
	case "requests":
		out["requests"] = requestSummary(m.Requests)
	case "next":
		out["next"] = m.Next
		var ids []string
		for _, next := range m.Next {
			ids = append(ids, next.CardID)
		}
		out["cards"] = namedCards(m, ids)
	case "flow":
		out["flow"] = m.Flow
		var ids []string
		for _, stage := range m.Flow {
			ids = append(ids, stage.CardIDs...)
		}
		out["cards"] = namedCards(m, ids)
	default:
		return nil, exitcode.UsageError("unknown board view %q", view)
	}
	return out, nil
}

// Preserve the full model's publication fields, including optional project and generation.
func writeSelectionJSON(w io.Writer, m board.Model, out map[string]any) error {
	out["schema"] = m.Schema
	out["version"] = m.Version
	out["generated_at"] = m.GeneratedAt
	out["published_at"] = m.PublishedAt
	out["stale"] = m.Stale
	out["published_age_seconds"] = m.PublishedAgeSeconds
	out["sessions"] = m.Sessions
	if m.Project != "" {
		out["project"] = m.Project
	}
	if m.Generation != 0 {
		out["generation"] = m.Generation
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func taskCard(m board.Model, id string) (board.Card, bool) {
	matches := func(c board.Card) bool { return c.ID == id || slices.Contains(c.Aliases, id) }
	for _, column := range m.Columns {
		if i := slices.IndexFunc(column.Cards, matches); i >= 0 {
			return column.Cards[i], true
		}
	}
	if i := slices.IndexFunc(m.Historical, matches); i >= 0 {
		return m.Historical[i], true
	}
	return board.Card{}, false
}

type cardSummary struct {
	ID        string        `json:"id"`
	Title     string        `json:"title"`
	Stage     board.Stage   `json:"stage"`
	Owners    []board.Owner `json:"owners"`
	WaitsOn   []board.Owner `json:"waits_on"`
	UpdatedAt time.Time     `json:"updated_at"`
}

// namedCards follows the view's order, including Flow's forge-only and historical cards.
func namedCards(m board.Model, ids []string) []cardSummary {
	cards := m.FlowCards()
	out := make([]cardSummary, 0, len(ids))
	for _, id := range ids {
		if c, ok := cards[id]; ok {
			out = append(out, cardSummary{ID: c.ID, Title: c.Title, Stage: c.Stage, Owners: c.Owners, WaitsOn: c.WaitsOn, UpdatedAt: c.UpdatedAt})
			delete(cards, id)
		}
	}
	return out
}

type requestRow struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Subject string   `json:"subject"`
	From    string   `json:"from"`
	To      []string `json:"to"`
	Created string   `json:"created"`
	ReplyBy string   `json:"reply_by,omitempty"`
}

func requestSummary(v board.RequestView) map[string]any {
	groups := make([]map[string]any, 0)
	for _, group := range v.RecentGroups() {
		shown := group.ShownRequests()
		rows := make([]requestRow, 0, len(shown))
		for _, r := range shown {
			m := r.Message
			rows = append(rows, requestRow{ID: m.ID, Kind: m.Kind, Subject: m.Subject, From: m.From, To: m.To, Created: m.Created, ReplyBy: m.ReplyBy})
		}
		groups = append(groups, map[string]any{"addressee": group.Addressee, "total": len(group.Requests), "shown": rows})
	}
	return map[string]any{
		"recent": len(v.Recent), "older": len(v.Older), "undated": len(v.Undated),
		"coverage": v.Coverage, "recent_no_direct_reply": v.NoDirectReply,
		"recent_unknown_scope": v.UnknownScope, "groups": groups,
	}
}
