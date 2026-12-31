package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

var viewNames = board.ViewNames()
var viewList = strings.Join(viewNames, ", ")

// writeSelection renders a question against the same projected publication as the full board.
func writeSelection(ctx context.Context, w io.Writer, state board.Snapshot, m board.Model, view, task string, asJSON bool) error {
	if task == "" {
		spec, err := board.SelectView(ctx, view, state, &m, !asJSON)
		if err != nil {
			return err
		}
		if !asJSON {
			return spec.WriteText(w, m)
		}
		return writeSelectionJSON(w, m, spec.JSONFields(m))
	}

	id := task
	if canonical, ok := m.Redirects[task]; ok {
		id = canonical
	}
	card, err := taskCard(m, id)
	if err != nil {
		if state.IsLegacyPublicTaskAlias(task) {
			return exitcode.UsageError("this ID is from an older board version; run amq-board catalogue to get the current one")
		}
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
	out := map[string]any{"task": board.PublicCard(m, card)}
	if id != task {
		out["redirected_from"] = task
	}
	return writeSelectionJSON(w, m, out)
}

// Preserve the full model's publication fields, including optional project and generation.
func writeSelectionJSON(w io.Writer, m board.Model, out map[string]any) error {
	out["schema"] = m.Schema
	out["version"] = m.Version
	out["generated_at"] = m.GeneratedAt
	out["published_at"] = m.PublishedAt
	out["stale"] = m.Stale
	out["published_age_seconds"] = m.PublishedAgeSeconds
	if m.Refresh != nil {
		out["refresh"] = m.Refresh
	}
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
	anchors := map[string][]string{}
	for _, entry := range m.Catalogue {
		for _, anchor := range entry.AdmissionAnchors {
			anchors[anchor] = append(anchors[anchor], entry.ID)
		}
	}
	visit := func(cards []board.Card) {
		for _, c := range cards {
			rank := taskMatchFor(c, id)
			if rank == noTaskMatch && slices.Contains(anchors[id], c.ID) {
				rank = matchReference
			}
			if rank == noTaskMatch && slices.Contains(board.PublicCard(m, c).Aliases, id) {
				rank = matchAlias
			}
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
