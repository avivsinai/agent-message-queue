package board

import (
	"path/filepath"
	"sort"
	"strings"

	usagefacts "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

// TeamView groups declared seats in the published session order.
type TeamView struct {
	// Sessions contains only sessions with at least one declared non-
	// coordinator role. A lead is not required. Other observed seats are
	// explicit rather than being mistaken for teams or coders.
	Sessions  []TeamSession `json:"sessions"`
	NotOnTeam []TeamSeat    `json:"not_on_team"`
}

// TeamSession contains only the declared members of one session. Agents is
// empty, never null, when the session has no seats.
type TeamSession struct {
	Session string     `json:"session"`
	Agents  []TeamSeat `json:"agents"`
}

// TeamSeat combines an exact session/handle's declared launch facts with
// Floor and usage evidence. Activity never changes State: the latter remains
// the Floor's evidence-driven state. Spend is the seven-day usage total;
// absence and unpriced or partial measurements stay distinguishable.
type TeamSeat struct {
	Session  string                 `json:"session"`
	Handle   string                 `json:"handle"`
	Role     string                 `json:"role"`
	Cwd      string                 `json:"cwd"`
	Model    string                 `json:"model"`
	Harness  string                 `json:"harness,omitempty"`
	State    StationState           `json:"state"`
	StateWhy string                 `json:"state_why,omitempty"`
	Activity *presence.HookActivity `json:"activity,omitempty"`
	Spend    *Usage                 `json:"spend,omitempty"`
}

// readTeam is the seat projection shared by the Team and Coders views.
// Working directories are private. Only their basename is a useful label;
// the home directory itself is Home, never its private path.
func readTeam(roster []RosterSession, stations []Station, usage *UsageView) TeamView {
	return readTeamWithHome(roster, stations, usage, "")
}

func readTeamWithHome(roster []RosterSession, stations []Station, usage *UsageView, home string) TeamView {
	return readTeamWithRecords(roster, stations, usage, home, nil)
}

func readTeamWithRecords(roster []RosterSession, stations []Station, usage *UsageView, home string, records map[string]teamRecordFacts) TeamView {
	stationIndex := make(map[usagefacts.RosterKey]Station, len(stations))
	for _, station := range stations {
		stationIndex[usagefacts.RosterKey{Session: station.Session, Handle: station.Handle}] = station
	}
	perSeatUsage := make(map[usagefacts.RosterKey][]Usage)
	if usage != nil {
		for _, account := range usage.Accounts {
			for _, worker := range account.Workers {
				key := usagefacts.RosterKey{Session: worker.Session, Handle: worker.Handle}
				perSeatUsage[key] = sumUsage(perSeatUsage[key], worker.Usage)
			}
		}
	}
	seen := map[usagefacts.RosterKey]bool{}
	setUsage := func(seat *TeamSeat, key usagefacts.RosterKey, legacy []Usage) {
		rows, ok := perSeatUsage[key]
		if !ok {
			// Legacy inputs can already carry the exact per-seat aggregation.
			rows = legacy
		}
		for _, usage := range sumUsage(nil, rows) {
			if usage.Window == usagefacts.Window7d {
				spend := usage
				seat.Spend = &spend
				break
			}
		}
	}
	out := TeamView{Sessions: make([]TeamSession, 0, len(roster)), NotOnTeam: []TeamSeat{}}
	for _, group := range roster {
		session := TeamSession{Session: group.Session, Agents: make([]TeamSeat, 0, len(group.Agents)+len(group.Quiet))}
		for _, agent := range append(append([]RosterAgent(nil), group.Agents...), group.Quiet...) {
			key := usagefacts.RosterKey{Session: agent.Session, Handle: agent.Handle}
			seen[key] = true
			if agent.Human {
				continue
			}
			station, measured := stationIndex[key]
			if agent.Role == "" && !measured && len(perSeatUsage[key])+len(agent.Usage) == 0 {
				continue
			}
			// No recent station is off, not an unmeasured state. An existing
			// station with no reading is the distinct unknown case.
			seat := TeamSeat{Session: agent.Session, Handle: agent.Handle, Role: agent.Role, Cwd: teamCwd(agent.Cwd, home), Model: agent.Model, Harness: agent.Harness, State: StationOff, StateWhy: "no recent seat evidence"}
			if record, ok := records[seat.Session]; ok && !record.closed {
				if model, declared := record.models[key]; declared {
					seat.Model = model
				}
			}
			if measured {
				seat.State, seat.StateWhy = station.State, station.StateWhy
				if seat.State == "" {
					seat.State = StationUnknown
				}
				seat.Activity = publicHookActivity(station.HookActivity)
			}
			setUsage(&seat, key, agent.Usage)
			session.Agents = append(session.Agents, seat)
		}
		sort.SliceStable(session.Agents, func(i, j int) bool {
			return session.Agents[i].Role == "lead" && session.Agents[j].Role != "lead"
		})
		hasTeamRole := false
		for _, seat := range session.Agents {
			if seat.Role != "" && seat.Role != "coordinator" {
				hasTeamRole = true
			}
		}
		record, recorded := records[group.Session]
		if !hasTeamRole && (!recorded || record.closed) {
			for _, seat := range session.Agents {
				if seat.Role != "coordinator" {
					out.NotOnTeam = append(out.NotOnTeam, seat)
				}
			}
			continue
		}
		out.Sessions = append(out.Sessions, session)
	}
	for _, station := range stations {
		key := usagefacts.RosterKey{Session: station.Session, Handle: station.Handle}
		if seen[key] {
			continue
		}
		seat := TeamSeat{Session: station.Session, Handle: station.Handle, Harness: station.Harness, State: station.State, StateWhy: station.StateWhy}
		if seat.State == "" {
			seat.State = StationUnknown
		}
		seat.Activity = publicHookActivity(station.HookActivity)
		setUsage(&seat, key, nil)
		out.NotOnTeam = append(out.NotOnTeam, seat)
	}
	return out
}

// teamCwd never publishes a working-directory hierarchy. Home identifies
// only an exact home-directory match. A child or unrelated path is a label.
func teamCwd(cwd, home string) string {
	if cwd == "" {
		return ""
	}
	if home != "" {
		rel, err := filepath.Rel(filepath.Clean(home), filepath.Clean(cwd))
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			if rel == "." {
				return "Home"
			}
		}
	}
	base := filepath.Base(strings.ReplaceAll(cwd, "\\", "/"))
	if ValidHarnessID(base) {
		return opaqueContainerRef("cwd", base).String()
	}
	return base
}
