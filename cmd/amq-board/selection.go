package main

import (
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

const viewList = "inbox, flow, floor, cost, requests, sources, next"

var viewNames = strings.Split(viewList, ", ")

// writeSelection renders a question against the same projected publication as the full board.
func writeSelection(w io.Writer, state board.Snapshot, m board.Model, view, task string, asJSON bool) error {
	if task == "" {
		if view == "inbox" {
			if err := state.FillInbox(&m.Inbox, !asJSON); err != nil {
				return err
			}
		}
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
	card, err := taskCard(m, id)
	if err != nil {
		return err
	}
	if err := state.FillCard(&card, asJSON); err != nil {
		return err
	}
	redirected := ""
	if id != task {
		redirected = task
	}
	if !asJSON {
		return board.WriteCardText(w, m, card, redirected)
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

type taskMatch int

const (
	matchCardID taskMatch = iota
	matchAlias
	matchReference
	noTaskMatch
)

func taskMatchFor(c board.Card, id string) taskMatch {
	if c.ID == id {
		return matchCardID
	}
	if slices.Contains(c.Aliases, id) {
		return matchAlias
	}
	for _, ref := range c.Refs {
		if ref.String() == id {
			return matchReference
		}
		switch ref.Kind {
		case board.RefBead:
			if ref.ID == id {
				return matchReference
			}
		case board.RefForge:
			_, number, ok := strings.Cut(ref.ID, "#")
			if ref.ID == id || (ok && number != "" && (id == number || id == "#"+number)) {
				return matchReference
			}
		}
	}
	return noTaskMatch
}

// A card can appear in several projections. Keep the first copy of each
// ID at the strongest matching tier across the entire publication.
func taskCard(m board.Model, id string) (board.Card, error) {
	best := noTaskMatch
	matches := make(map[string]board.Card)
	visit := func(cards []board.Card) {
		for _, c := range cards {
			rank := taskMatchFor(c, id)
			if rank == noTaskMatch || rank > best {
				continue
			}
			if rank < best {
				clear(matches)
				best = rank
			}
			if _, seen := matches[c.ID]; !seen {
				matches[c.ID] = c
			}
		}
	}
	for _, col := range m.Columns {
		visit(col.Cards)
	}
	visit(m.Historical)
	visit(m.Forge)
	switch len(matches) {
	case 0:
		return board.Card{}, exitcode.NotFoundError("task not found: %q", id)
	case 1:
		for _, c := range matches {
			return c, nil
		}
	}
	return board.Card{}, exitcode.UsageError("ambiguous task %q matches %q", id, slices.Sorted(maps.Keys(matches)))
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
