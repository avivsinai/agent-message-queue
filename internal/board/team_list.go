package board

import (
	"cmp"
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
	PanelID               string
	StandalonePanel       bool
}

type TeamListFilter struct {
	Kind, Label string
	Count       int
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
			ID:      "team-list-" + strings.TrimPrefix(stationPlateID(node.Session, node.Handle), "station-"),
			Session: node.Session, Handle: node.Handle, Team: teamName,
			Model: cmp.Or(node.ModelLabel, node.Model), State: node.State, StateWord: node.StateWord,
			WaitingCount: node.WaitingCount, Coordinator: coordinator, Lead: lead,
			PanelID: teamSessionID(node.Session),
		}
		if coordinator {
			row.PanelID = "team-coordinator"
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
		state := StationState(node.State)
		if measured {
			state = station.State
		}
		var groups []string
		if stationNeedsLook(state) {
			groups = append(groups, "look")
		}
		if node.WaitingCount > 0 {
			groups = append(groups, "you")
		}
		switch state {
		case StationWorking:
			groups = append(groups, "working")
		case StationQuiet:
			groups = append(groups, "idle")
		}
		row.Groups = strings.Join(groups, " ")
		rows = append(rows, row)
	}
	if org.Root != nil {
		add(*org.Root, "All teams", true, false)
	}
	teamSessions := map[string]bool{}
	for _, team := range org.Teams {
		teamSessions[team.Session] = true
		for _, node := range team.Leads {
			add(node, team.Name, false, true)
		}
		for _, group := range [][]TeamOrgNode{team.Consultants, team.Coders, team.Others} {
			for _, node := range group {
				add(node, team.Name, false, false)
			}
		}
	}
	skip := map[teamOrgSeatKey]bool{}
	models := map[teamOrgSeatKey]string{}
	for _, group := range m.Roster {
		for _, seat := range append(append([]RosterAgent{}, group.Agents...), group.Quiet...) {
			models[teamOrgSeatKey{session: seat.Session, handle: seat.Handle}] = seat.Model
			if seat.Human || seat.Role == "coordinator" {
				skip[teamOrgSeatKey{session: seat.Session, handle: seat.Handle}] = true
			}
		}
	}
	for _, station := range m.Stations {
		key := teamOrgSeatKey{session: station.Session, handle: station.Handle}
		if seen[key] || skip[key] || teamSessions[station.Session] {
			continue
		}
		node := TeamOrgNode{Session: station.Session, Handle: station.Handle, Model: models[key],
			State: string(station.State), StateWord: teamStationWord(station.State)}
		add(node, "Not on a team", false, false)
		row := &rows[len(rows)-1]
		row.StandalonePanel = true
		row.PanelID = row.ID + "-panel"
	}
	counts := map[string]int{"all": len(rows)}
	for _, row := range rows {
		for _, group := range strings.Fields(row.Groups) {
			counts[group]++
		}
	}
	filters := []TeamListFilter{}
	for _, filter := range []struct{ kind, label string }{{"all", "All"}, {"look", "Needs a look"}, {"you", "Waiting on you"}, {"working", "Working"}, {"idle", "Idle"}} {
		filters = append(filters, TeamListFilter{Kind: filter.kind, Label: filter.label, Count: counts[filter.kind]})
	}
	return rows, filters
}
