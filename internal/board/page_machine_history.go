package board

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const defaultHistoryWindow = "7d"
const machineHistoryModelLimit = 20
const machineHistoryOtherProjectLimit = 10

// MachineTokens reports all four token components once. Total includes cache
// reads as well as input, output, and the complete cache-write figure.
type MachineTokens struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	Fresh      int64 `json:"fresh"`
	Total      int64 `json:"total"`
}

func (t *MachineTokens) add(counts usage.Counts) {
	t.Input += counts.In
	t.Output += counts.Out
	t.CacheRead += counts.CacheRead
	// CacheWrite already contains the one-hour component.
	t.CacheWrite += counts.CacheWrite
	t.Fresh = t.Input + t.Output + t.CacheWrite
	t.Total = t.Fresh + t.CacheRead
}

type MachineHistoryHour struct {
	Hour     time.Time     `json:"hour"`
	Tokens   MachineTokens `json:"tokens"`
	Unpriced int64         `json:"unpriced_tokens"`
	Current  bool          `json:"current,omitempty"`
	Partial  bool          `json:"partial,omitempty"`
}

type MachineHistoryPass struct {
	State                   string     `json:"state"`
	FilesDiscovered         int        `json:"files_discovered"`
	FilesRead               int        `json:"files_read"`
	FilesReused             int        `json:"files_reused"`
	BytesRead               int64      `json:"bytes_read"`
	More                    bool       `json:"more"`
	UnknownVersionResponses int        `json:"unknown_version_responses"`
	MalformedRows           int        `json:"malformed_rows"`
	ReadErrors              int        `json:"read_errors,omitempty"`
	OversizeRecords         int        `json:"oversize_records,omitempty"`
	StartedAt               *time.Time `json:"started_at,omitempty"`
	FinishedAt              *time.Time `json:"finished_at,omitempty"`
	ErrorCodes              []string   `json:"error_codes"`
}

type MachineHistoryModel struct {
	Model    string        `json:"model"`
	Harness  string        `json:"harness"`
	Tokens   MachineTokens `json:"tokens"`
	CostUSD  *float64      `json:"cost_usd"`
	CostKind string        `json:"cost_kind"`
	Unpriced int64         `json:"unpriced_tokens"`
	Other    bool          `json:"other,omitempty"`
}

// MachineHistoryPart holds one group total. An unrecorded group has no
// reported counters: its token and unpriced fields are null, not fake zeros.
type MachineHistoryPart struct {
	Recorded bool           `json:"recorded,omitempty"`
	Tokens   *MachineTokens `json:"tokens"`
	CostUSD  *float64       `json:"cost_usd"`
	CostKind string         `json:"cost_kind"`
	Unpriced *int64         `json:"unpriced_tokens"`
}

type MachineHistorySeat struct {
	Handle   string             `json:"handle,omitempty"`
	Session  string             `json:"session,omitempty"`
	Label    string             `json:"label,omitempty"`
	Harness  []string           `json:"harnesses"`
	Tokens   MachineTokens      `json:"tokens"`
	CostUSD  *float64           `json:"cost_usd"`
	CostKind string             `json:"cost_kind"`
	Unpriced int64              `json:"unpriced_tokens"`
	Subagent MachineHistoryPart `json:"subagent"`
	Other    bool               `json:"other,omitempty"`
}

// MachineHistoryTeamSeat uses declared role/program metadata from the shared
// seat projection and only list-priced history for its usage.
type MachineHistoryTeamSeat struct {
	ID       string             `json:"id"`
	Handle   string             `json:"handle"`
	Role     string             `json:"role"`
	Program  string             `json:"program"`
	Usage    MachineHistoryPart `json:"usage"`
	Subagent MachineHistoryPart `json:"subagent"`
}

type MachineHistoryTeam struct {
	ID        string                   `json:"id"`
	Name      string                   `json:"name"`
	SeatCount int                      `json:"seat_count"`
	Seats     []MachineHistoryTeamSeat `json:"seats"`
	Usage     MachineHistoryPart       `json:"usage"`
}

type MachineHistoryOther struct {
	Sessions *int                    `json:"sessions"`
	Usage    MachineHistoryPart      `json:"usage"`
	Projects []MachineHistoryProject `json:"projects"`
}

type MachineHistoryProject struct {
	ID       string        `json:"id"`
	Label    string        `json:"label"`
	Tokens   MachineTokens `json:"tokens"`
	CostUSD  *float64      `json:"cost_usd"`
	CostKind string        `json:"cost_kind"`
	Unpriced int64         `json:"unpriced_tokens"`
}

// MachineHistory is the safe machine-facing projection. The raw merge stays
// in Model.MachineHistoryData and is not serialized into the project model.
type MachineHistory struct {
	Enabled              bool                    `json:"enabled"`
	State                string                  `json:"state"`
	Window               string                  `json:"window"`
	Hourly               []MachineHistoryHour    `json:"hourly"`
	From                 *time.Time              `json:"from"`
	To                   *time.Time              `json:"to"`
	SourceTime           *time.Time              `json:"source_time"`
	PublishedAt          *time.Time              `json:"published_at"`
	PublishedAgeSeconds  *int64                  `json:"published_age_seconds"`
	Stale                bool                    `json:"stale"`
	PublicationErrorCode string                  `json:"publication_error_code,omitempty"`
	IndexRevision        uint64                  `json:"index_revision"`
	TokenTotal           *MachineTokens          `json:"token_total"`
	CostUSD              *float64                `json:"cost_usd"`
	CostKind             string                  `json:"cost_kind"`
	UnpricedTokens       *int64                  `json:"unpriced_tokens"`
	Projects             []MachineHistoryProject `json:"projects"`
	Models               []MachineHistoryModel   `json:"models"`
	Hosts                []MachineHistoryHost    `json:"hosts,omitempty"`
	HostWarnings         []string                `json:"host_warnings,omitempty"`
	Seats                []MachineHistorySeat    `json:"seats"`
	Other                []MachineHistorySeat    `json:"other"`
	Teams                []MachineHistoryTeam    `json:"teams"`
	ProjectNotOnTeam     MachineHistoryPart      `json:"project_not_on_team"`
	OtherOnMachine       MachineHistoryOther     `json:"other_on_machine"`
	PricesAsOf           string                  `json:"prices_as_of,omitempty"`
	PricingBasis         string                  `json:"pricing_basis"`
	Pass                 MachineHistoryPass      `json:"pass"`
	ErrorCodes           []string                `json:"error_codes"`
	Partial              bool                    `json:"partial"`
	Full                 bool                    `json:"full"`
	UnindexedFiles       int                     `json:"unindexed_files"`
	// unsaved is true when collection is on and no saved view exists. A saved
	// view that cannot be read leaves it false.
	unsaved bool
}

type machineAggregate struct {
	tokens   MachineTokens
	cost     *float64
	costKind string
	unpriced int64
}

func (a *machineAggregate) add(bucket usage.HistoryBucket) {
	a.tokens.add(bucket.Counts)
	a.unpriced += bucket.Counts.Unpriced
	if bucket.Counts.Cost != nil {
		kind := bucket.CostKind
		if kind == "" {
			kind = bucket.Counts.CostKind
		}
		a.addCost(*bucket.Counts.Cost, kind)
	}
}

func (a *machineAggregate) addCost(value float64, kind string) {
	first := a.cost == nil
	if first {
		zero := 0.0
		a.cost = &zero
	}
	*a.cost += value
	if first {
		a.costKind = kind
	} else if a.costKind != kind {
		a.costKind = "mixed"
	}
}

func machineCostKind(a machineAggregate) string {
	if a.cost == nil {
		return "unpriced"
	}
	switch a.costKind {
	case "catalog estimate", "catalog_estimate", usage.ListPrice, "list_price_equivalent":
		return "list_price_equivalent"
	default:
		return "unpriced"
	}
}

// NormalizeHistoryWindow admits only the selector's documented windows.
// Callers use an empty result to select the default seven-day window.
func NormalizeHistoryWindow(window string) string {
	switch window {
	case "5h", "7d", "30d", "all":
		return window
	default:
		return ""
	}
}

func validMachineHistoryWindow(window string) bool {
	return NormalizeHistoryWindow(window) != ""
}

// machineHistoryStart is the first hour of a window that ends at now, or nil
// for the whole history.
func machineHistoryStart(window string, now time.Time) *time.Time {
	duration := 7 * 24 * time.Hour
	switch window {
	case "all":
		return nil
	case "5h":
		duration = 5 * time.Hour
	case "30d":
		duration = 30 * 24 * time.Hour
	}
	return machineHistoryTime(now.Add(-duration).Truncate(time.Hour))
}

func inMachineHistoryWindow(at time.Time, start *time.Time, now time.Time) bool {
	hour := at.Truncate(time.Hour)
	return start == nil || !hour.Before(*start) && !hour.After(now.Truncate(time.Hour))
}

func machineHistoryTime(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	value = value.UTC()
	return &value
}

func machineHistoryPass(pass *edge.HistoryPass) MachineHistoryPass {
	out := MachineHistoryPass{State: "reading", ErrorCodes: []string{}}
	if pass == nil {
		return out
	}
	out.State = pass.State
	out.FilesDiscovered, out.FilesRead, out.FilesReused = pass.FilesDiscovered, pass.FilesRead, pass.FilesReused
	out.BytesRead, out.More = pass.BytesRead, pass.More
	out.UnknownVersionResponses, out.MalformedRows = pass.UnknownVersionResponses, pass.MalformedRows
	out.ReadErrors, out.OversizeRecords = pass.ReadErrors, pass.OversizeRecords
	out.StartedAt, out.FinishedAt = machineHistoryTime(pass.StartedAt), machineHistoryTime(pass.FinishedAt)
	out.ErrorCodes = append(out.ErrorCodes, pass.ErrorCodes...)
	return out
}

type seatHistoryRow struct {
	key       usage.RosterKey
	otherID   string
	aggregate machineAggregate
	harnesses map[string]bool
	subagent  machineAggregate
	subagents bool
}

type machineHistoryTeamRef struct{ team, seat int }

type machineProjectAggregate struct {
	all, other machineAggregate
	hasOther   bool
}

func machinePart(aggregate machineAggregate, recorded bool) MachineHistoryPart {
	out := MachineHistoryPart{Recorded: recorded, CostUSD: aggregate.cost, CostKind: machineCostKind(aggregate)}
	if recorded {
		tokens, unpriced := aggregate.tokens, aggregate.unpriced
		out.Tokens, out.Unpriced = &tokens, &unpriced
	}
	return out
}

// The shared TeamView is the only source for declared seats, roles and
// programs. Its project-window Spend is deliberately not passed here.
func prepareMachineHistoryTeams(view TeamView) ([]MachineHistoryTeam, map[usage.RosterKey]machineHistoryTeamRef) {
	teams := make([]MachineHistoryTeam, 0, len(view.Sessions))
	members := map[usage.RosterKey]machineHistoryTeamRef{}
	for _, session := range view.Sessions {
		digest := sha256.Sum256([]byte("history-team\x00" + session.Session))
		team := MachineHistoryTeam{ID: "t-" + hex.EncodeToString(digest[:8]), Name: clean(sessionLabel(session.Session)), SeatCount: len(session.Agents), Seats: []MachineHistoryTeamSeat{}}
		for _, seat := range session.Agents {
			seatDigest := sha256.Sum256([]byte("history-team-seat\x00" + seat.Session + "\x00" + seat.Handle))
			ref := machineHistoryTeamRef{team: len(teams), seat: len(team.Seats)}
			key := usage.RosterKey{Session: seat.Session, Handle: seat.Handle}
			members[key] = ref
			team.Seats = append(team.Seats, MachineHistoryTeamSeat{ID: "s-" + hex.EncodeToString(seatDigest[:6]), Handle: clean(seat.Handle), Role: clean(strings.ReplaceAll(seat.Role, "_", " ")), Program: clean(seat.Harness)})
		}
		teams = append(teams, team)
	}
	return teams, members
}

func finishMachineHistoryTeams(teams []MachineHistoryTeam, members map[usage.RosterKey]machineHistoryTeamRef, seats map[string]*seatHistoryRow) {
	for key, ref := range members {
		row := seats[key.Session+"\x00"+key.Handle]
		if row == nil {
			continue
		}
		seat := &teams[ref.team].Seats[ref.seat]
		seat.Usage = machinePart(row.aggregate, true)
		seat.Subagent = machinePart(row.subagent, row.subagents)
		if seat.Program == "" {
			harnesses := make([]string, 0, len(row.harnesses))
			for harness := range row.harnesses {
				harnesses = append(harnesses, harness)
			}
			sort.Strings(harnesses)
			seat.Program = clean(strings.Join(harnesses, ", "))
		}
	}
	for i := range teams {
		seats := teams[i].Seats
		sort.Slice(seats, func(i, j int) bool {
			if before, ordered := machineCostBefore(seats[i].Usage.CostUSD, seats[j].Usage.CostUSD); ordered {
				return before
			}
			if seats[i].Handle != seats[j].Handle {
				return seats[i].Handle < seats[j].Handle
			}
			return seats[i].ID < seats[j].ID
		})
	}
	sort.Slice(teams, func(i, j int) bool {
		if before, ordered := machineCostBefore(teams[i].Usage.CostUSD, teams[j].Usage.CostUSD); ordered {
			return before
		}
		if teams[i].Name != teams[j].Name {
			return teams[i].Name < teams[j].Name
		}
		return teams[i].ID < teams[j].ID
	})
}

func historyProjectDir(cwd, projectDir string) bool {
	if cwd == "" || projectDir == "" {
		return false
	}
	// This is a lexical comparison only. No path is resolved, read or emitted.
	cwd = path.Clean(strings.ReplaceAll(cwd, "\\", "/"))
	projectDir = path.Clean(strings.ReplaceAll(projectDir, "\\", "/"))
	return cwd == projectDir || projectDir != "/" && strings.HasPrefix(cwd, strings.TrimRight(projectDir, "/")+"/")
}

// projectMachineHistory performs no I/O. Mapping and declared teams come
// from the already loaded board model; raw transcript identifiers stay here.
func projectMachineHistory(merge usage.HistoryMerge, pass *edge.HistoryPass, now time.Time, window string, mapping usage.Mapping, teamView TeamView, projectDir string, labelKey []byte) MachineHistory {
	out := MachineHistory{
		Enabled: true, Window: window, Hourly: []MachineHistoryHour{},
		Models: []MachineHistoryModel{}, Projects: []MachineHistoryProject{}, Seats: []MachineHistorySeat{}, Other: []MachineHistorySeat{},
		Teams: []MachineHistoryTeam{}, OtherOnMachine: MachineHistoryOther{Projects: []MachineHistoryProject{}},
		PricingBasis: "list_price_equivalent", ErrorCodes: []string{},
	}
	if !validMachineHistoryWindow(window) {
		out.Window = defaultHistoryWindow
	}
	out.Pass = machineHistoryPass(pass)
	out.IndexRevision = merge.Stats.Revision
	out.Full, out.UnindexedFiles = merge.Stats.Full, merge.Stats.UnindexedFiles
	out.SourceTime = machineHistoryTime(now)
	if out.SourceTime == nil {
		out.State, out.ErrorCodes = "failed", []string{"invalid_source_time"}
		return out
	}
	now = now.UTC()
	out.To = machineHistoryTime(now)
	currentHour := now.Truncate(time.Hour)
	start := machineHistoryStart(out.Window, now)
	out.From = start
	selectedBuckets := 0
	type modelRow struct {
		model, harness string
		aggregate      machineAggregate
	}
	models := map[[2]string]*modelRow{}
	projects := map[string]*machineProjectAggregate{}
	seats := map[string]*seatHistoryRow{}
	hours := map[time.Time]*machineAggregate{}
	teams, teamMembers := prepareMachineHistoryTeams(teamView)
	out.Teams = teams
	teamTotals, teamRecorded := make([]machineAggregate, len(teams)), make([]bool, len(teams))
	otherSessions := map[string]bool{}
	var total, project, other machineAggregate
	projectRecorded, otherRecorded := false, false
	for _, bucket := range merge.Buckets {
		hour := bucket.Time.UTC().Truncate(time.Hour)
		if !inMachineHistoryWindow(hour, start, now) {
			continue
		}
		if out.Window == "all" && (out.From == nil || hour.Before(*out.From)) {
			out.From = machineHistoryTime(hour)
		}
		selectedBuckets++
		total.add(bucket)
		mKey := [2]string{bucket.Model, bucket.Harness}
		row := models[mKey]
		if row == nil {
			row = &modelRow{model: bucket.Model, harness: bucket.Harness}
			models[mKey] = row
		}
		row.aggregate.add(bucket)
		// Slash-equivalent directories belong to one project row. This is
		// lexical normalization, not filesystem access or path serialization.
		cwd := filepath.Clean(bucket.Cwd)
		projectRow := projects[cwd]
		if projectRow == nil {
			projectRow = &machineProjectAggregate{}
			projects[cwd] = projectRow
		}
		projectRow.all.add(bucket)
		if hours[hour] == nil {
			hours[hour] = &machineAggregate{}
		}
		hours[hour].add(bucket)
		seat, mapped := mapping[usage.SessionRef{Harness: bucket.Harness, ID: bucket.Session}]
		key := seat.Session + "\x00" + seat.Handle
		if !mapped {
			key = bucket.Harness + "\x00" + bucket.Session
		}
		member, onTeam := teamMembers[seat]
		if mapped && onTeam {
			teamTotals[member.team].add(bucket)
			teamRecorded[member.team] = true
		} else if historyProjectDir(bucket.Cwd, projectDir) {
			project.add(bucket)
			projectRecorded = true
		} else {
			other.add(bucket)
			otherSessions[bucket.Harness+"\x00"+bucket.Session] = true
			projectRow.other.add(bucket)
			projectRow.hasOther, otherRecorded = true, true
		}
		s := seats[key]
		if s == nil {
			s = &seatHistoryRow{key: seat, harnesses: map[string]bool{}}
			if !mapped {
				digest := sha256.Sum256([]byte("history-session\x00" + key))
				s.otherID = "s-" + hex.EncodeToString(digest[:6])
			}
			seats[key] = s
		}
		s.aggregate.add(bucket)
		s.harnesses[bucket.Harness] = true
		if bucket.Subagent {
			s.subagent.add(bucket)
			s.subagents = true
		}
	}
	if selectedBuckets > 0 {
		tokens, unpriced := total.tokens, total.unpriced
		out.TokenTotal, out.UnpricedTokens = &tokens, &unpriced
	}
	out.CostUSD, out.CostKind = total.cost, machineCostKind(total)
	out.ProjectNotOnTeam = machinePart(project, projectRecorded)
	out.OtherOnMachine.Usage = machinePart(other, otherRecorded)
	for i := range out.Teams {
		out.Teams[i].Usage = machinePart(teamTotals[i], teamRecorded[i])
	}
	if selectedBuckets > 0 {
		sessions := len(otherSessions)
		out.OtherOnMachine.Sessions = &sessions
	}
	finishMachineHistoryTeams(out.Teams, teamMembers, seats)
	for hour, aggregate := range hours {
		out.Hourly = append(out.Hourly, MachineHistoryHour{Hour: hour, Tokens: aggregate.tokens, Unpriced: aggregate.unpriced,
			Current: hour.Equal(currentHour), Partial: hour.Equal(currentHour) && now.Before(hour.Add(time.Hour))})
	}
	sort.Slice(out.Hourly, func(i, j int) bool { return out.Hourly[i].Hour.Before(out.Hourly[j].Hour) })
	for _, row := range models {
		model := row.model
		if model == "" {
			model = "unknown model"
		}
		out.Models = append(out.Models, MachineHistoryModel{Model: model, Harness: row.harness, Tokens: row.aggregate.tokens,
			CostUSD: row.aggregate.cost, CostKind: machineCostKind(row.aggregate), Unpriced: row.aggregate.unpriced})
	}
	sort.Slice(out.Models, func(i, j int) bool {
		a, b := out.Models[i], out.Models[j]
		if before, ordered := machineCostBefore(a.CostUSD, b.CostUSD); ordered {
			return before
		}
		if a.Tokens.Total != b.Tokens.Total {
			return a.Tokens.Total > b.Tokens.Total
		}
		if a.Model != b.Model {
			return a.Model < b.Model
		}
		return a.Harness < b.Harness
	})
	if len(out.Models) > machineHistoryModelLimit {
		var tail machineAggregate
		for _, row := range out.Models[machineHistoryModelLimit:] {
			tail.tokens.add(usage.Counts{In: row.Tokens.Input, Out: row.Tokens.Output, CacheRead: row.Tokens.CacheRead, CacheWrite: row.Tokens.CacheWrite})
			tail.unpriced += row.Unpriced
			if row.CostUSD != nil {
				tail.addCost(*row.CostUSD, row.CostKind)
			}
		}
		out.Models = append(out.Models[:machineHistoryModelLimit], MachineHistoryModel{Model: "Other", Tokens: tail.tokens, CostUSD: tail.cost, CostKind: machineCostKind(tail), Unpriced: tail.unpriced, Other: true})
	}
	for _, s := range seats {
		harnesses := make([]string, 0, len(s.harnesses))
		for harness := range s.harnesses {
			harnesses = append(harnesses, harness)
		}
		sort.Strings(harnesses)
		row := MachineHistorySeat{Handle: s.key.Handle, Session: s.key.Session, Label: s.otherID, Harness: harnesses,
			Tokens: s.aggregate.tokens, CostUSD: s.aggregate.cost, CostKind: machineCostKind(s.aggregate), Unpriced: s.aggregate.unpriced,
			Subagent: machinePart(s.subagent, s.subagents)}
		if s.otherID != "" {
			row.Other = true
			out.Other = append(out.Other, row)
		} else {
			out.Seats = append(out.Seats, row)
		}
	}
	sortMachineSeats(out.Seats)
	sortMachineSeats(out.Other)
	baseNames := map[string]int{}
	for cwd := range projects {
		baseNames[historyProjectBase(cwd, labelKey)]++
	}
	for cwd, projectRow := range projects {
		label := historyProjectBase(cwd, labelKey)
		digest := keyedLabel(labelKey, "machine-history-project", "project", cwd)
		if baseNames[label] > 1 {
			label += " (" + digest[:6] + ")"
		}
		out.Projects = append(out.Projects, MachineHistoryProject{ID: "p-" + digest[:16], Label: label, Tokens: projectRow.all.tokens, CostUSD: projectRow.all.cost, CostKind: machineCostKind(projectRow.all), Unpriced: projectRow.all.unpriced})
		if projectRow.hasOther {
			out.OtherOnMachine.Projects = append(out.OtherOnMachine.Projects, MachineHistoryProject{ID: "p-" + digest[:16], Label: label, Tokens: projectRow.other.tokens, CostUSD: projectRow.other.cost, CostKind: machineCostKind(projectRow.other), Unpriced: projectRow.other.unpriced})
		}
	}
	sortMachineProjects(out.Projects)
	sortMachineProjects(out.OtherOnMachine.Projects)
	if len(out.OtherOnMachine.Projects) > machineHistoryOtherProjectLimit {
		out.OtherOnMachine.Projects = out.OtherOnMachine.Projects[:machineHistoryOtherProjectLimit]
	}
	out.ErrorCodes = machineHistoryErrorCodes(out.Pass.ErrorCodes)
	if out.Full {
		out.ErrorCodes = append(out.ErrorCodes, "history_full")
	}
	if merge.Stats.Pending {
		out.ErrorCodes = append(out.ErrorCodes, "history_pending")
	}
	sort.Strings(out.ErrorCodes)
	out.Partial = len(out.Hourly) > 0 && out.Hourly[len(out.Hourly)-1].Partial || merge.Stats.More || merge.Stats.Pending || out.Full
	failed := pass != nil && pass.State == "failed"
	switch {
	case failed:
		out.State = "failed"
	case merge.Stats.Pending && !merge.Stats.CacheHit:
		out.State = "pending"
	case pass == nil:
		out.State = "reading"
	case out.Partial || pass != nil && pass.State == "partial":
		out.State = "partial"
	default:
		out.State = "last complete"
	}
	return out
}

func machineCostBefore(a, b *float64) (before, ordered bool) {
	switch {
	case a == nil && b == nil:
		return false, false
	case a == nil:
		return false, true
	case b == nil:
		return true, true
	case *a != *b:
		return *a > *b, true
	default:
		return false, false
	}
}

func sortMachineSeats(rows []MachineHistorySeat) {
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if before, ordered := machineCostBefore(a.CostUSD, b.CostUSD); ordered {
			return before
		}
		if a.Tokens.Total != b.Tokens.Total {
			return a.Tokens.Total > b.Tokens.Total
		}
		if a.Handle != b.Handle {
			return a.Handle < b.Handle
		}
		if a.Session != b.Session {
			return a.Session < b.Session
		}
		return a.Label < b.Label
	})
}

func sortMachineProjects(rows []MachineHistoryProject) {
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if before, ordered := machineCostBefore(a.CostUSD, b.CostUSD); ordered {
			return before
		}
		if a.Tokens.Total != b.Tokens.Total {
			return a.Tokens.Total > b.Tokens.Total
		}
		return a.ID < b.ID
	})
}

var nativeHistoryProjectID = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func historyProjectBase(cwd string, labelKey []byte) string {
	trimmed := strings.TrimRight(strings.ReplaceAll(cwd, "\\", "/"), "/")
	if home, err := os.UserHomeDir(); err == nil && trimmed != "" &&
		path.Clean(strings.ReplaceAll(home, "\\", "/")) == path.Clean(trimmed) {
		return "Home"
	}
	label := clean(path.Base(trimmed))
	if trimmed == "" || label == "" || label == "/" || label == "." {
		return "Other projects"
	}
	if nativeHistoryProjectID.MatchString(label) {
		return "p-" + keyedLabel(labelKey, "machine-history-project", "project", cwd)[:16]
	}
	return label
}

// machineHistoryCauses names each history error code in plain words, in
// code order, each sentence once. The codes stay in the text and JSON faces.
var machineHistoryCauses = map[string]string{
	"cache_read":          "the saved history could not be read",
	"cache_write":         "the history could not be saved",
	"history_write":       "the history could not be saved",
	"unsupported_version": "a session file has an unknown format",
	"malformed":           "a session file has broken lines",
	"malformed_line":      "a session file has broken lines",
	"history_full":        "the history is full",
	"history_pending":     "the history is not ready yet",
	"history_recovered":   "the history was rebuilt",
	"merge_error":         "the history could not be combined",
	"collection_error":    "a history read failed",
}

// machineHistoryErrorCodes keeps the known codes, sorted and once each; an
// unknown code is a collection_error.
func machineHistoryErrorCodes(input []string) []string {
	seen := map[string]bool{}
	for _, code := range input {
		if _, known := machineHistoryCauses[code]; !known {
			code = "collection_error"
		}
		seen[code] = true
	}
	out := make([]string, 0, len(seen))
	for code := range seen {
		out = append(out, code)
	}
	sort.Strings(out)
	return out
}
