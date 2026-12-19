package board

import (
	"strings"
	"time"
)

// TeamListRow is the HTML-only flat projection of the existing Team chart and
// Station facts. It deliberately stays out of the machine Team view.
type TeamListRow struct {
	ID                    string
	Session, Handle       string
	Team                  string
	Model, Harness        string
	State, StateWord, Why string
	Doing                 string
	LastActivity, LastAt  string
	Groups                string
	WaitingCount          int
	Coordinator, Lead     bool
}

type TeamListFilter struct {
	Kind, Label string
	Count       int
}

func teamListNeedsLook(state StationState) bool {
	switch state {
	case StationDialog, StationModelError, StationLimit, StationStalled:
		return true
	default:
		return false
	}
}

func buildTeamListRows(m Model, org *TeamOrgPage) ([]TeamListRow, []TeamListFilter) {
	if org == nil {
		return nil, nil
	}
	stations := make(map[teamOrgSeatKey]Station, len(m.Stations))
	for _, station := range m.Stations {
		stations[teamOrgSeatKey{session: station.Session, handle: station.Handle}] = station
	}
	seen := map[teamOrgSeatKey]bool{}
	var rows []TeamListRow
	add := func(node TeamOrgNode, teamName string, coordinator, lead bool) {
		key := teamOrgSeatKey{session: node.Session, handle: node.Handle}
		if seen[key] {
			return
		}
		seen[key] = true
		station, measured := stations[key]
		row := TeamListRow{
			ID:      "team-list-" + node.Session + "-" + node.Handle,
			Session: node.Session, Handle: node.Handle, Team: teamName,
			Model: node.Model, State: node.State, StateWord: node.StateWord,
			WaitingCount: node.WaitingCount, Coordinator: coordinator, Lead: lead,
		}
		if row.Model == "" {
			row.Model = "model not recorded"
		}
		row.Doing = "not recorded"
		row.LastActivity = "not recorded"
		if measured {
			row.Harness = station.Harness
			row.Why = station.StateWhy
			if len(station.Now) > 0 {
				row.Doing = strings.Join(station.Now, "; ")
			} else {
				row.Doing = "No task"
			}
			if !station.LastActivity.IsZero() {
				row.LastActivity = age(m.GeneratedAt.Sub(station.LastActivity)) + " ago"
				row.LastAt = station.LastActivity.UTC().Format(time.RFC3339)
			}
		}
		var groups []string
		if teamListNeedsLook(StationState(node.State)) {
			groups = append(groups, "look")
		}
		if node.WaitingCount > 0 {
			groups = append(groups, "you")
		}
		switch StationState(node.State) {
		case StationWorking:
			groups = append(groups, "working")
		case StationQuiet:
			groups = append(groups, "idle")
		}
		if node.State == "starting" {
			groups = append(groups, "starting")
		}
		row.Groups = strings.Join(groups, " ")
		rows = append(rows, row)
	}
	if org.Root != nil {
		add(*org.Root, "All teams", true, false)
	}
	for _, team := range org.Teams {
		for _, node := range team.Leads {
			add(node, team.Name, false, true)
		}
		for _, group := range [][]TeamOrgNode{team.Consultants, team.Coders, team.Others} {
			for _, node := range group {
				add(node, team.Name, false, false)
			}
		}
	}
	counts := map[string]int{"all": len(rows)}
	for _, row := range rows {
		for _, group := range strings.Fields(row.Groups) {
			counts[group]++
		}
	}
	filters := []TeamListFilter{}
	for _, filter := range []struct{ kind, label string }{{"all", "All"}, {"look", "Needs a look"}, {"you", "Waiting on you"}, {"working", "Working"}, {"idle", "Idle"}, {"starting", "Starting"}} {
		if filter.kind == "starting" && counts[filter.kind] == 0 {
			continue
		}
		filters = append(filters, TeamListFilter{Kind: filter.kind, Label: filter.label, Count: counts[filter.kind]})
	}
	return rows, filters
}
