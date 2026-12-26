package board

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

const (
	coderNotRecorded = "not recorded"
	coderNotSet      = "not set"
)

// CoderRow shares its five public columns with HTML, text, and JSON. Floor
// state remains a machine fact beside the displayed state.
type CodersView struct {
	Rows      []CoderRow   `json:"coders"`
	Models    []CoderModel `json:"models"`
	ReadNotes []string     `json:"read_notes,omitempty"`
}

type CoderRow struct {
	Session       string         `json:"session"`
	Handle        string         `json:"handle"`
	Role          string         `json:"role,omitempty"`
	Cwd           string         `json:"cwd,omitempty"`
	ModelAlias    string         `json:"model"`
	ModelIDs      []string       `json:"model_ids"`
	ObservedModel *ObservedModel `json:"observed_model,omitempty"`
	ModelChoices  []string       `json:"model_choices"`
	// DeclaredModels pairs permitted aliases with reported ids for the shared
	// selector. The action still validates the declared alias strings.
	DeclaredModels []CoderModel           `json:"-"`
	Generation     string                 `json:"-"`
	TeamName       string                 `json:"team"`
	TeamHref       string                 `json:"team_href"`
	TeamLead       string                 `json:"team_lead,omitempty"`
	FloorState     StationState           `json:"floor_state,omitempty"`
	Activity       *presence.HookActivity `json:"activity,omitempty"`
	Spend          *Usage                 `json:"spend_7d,omitempty"`
	State          string                 `json:"state"`
	StateClass     string                 `json:"-"`
	StateWhy       string                 `json:"state_reason,omitempty"`
	Last           *CoderLastMessage      `json:"last"`
	LastAt         string                 `json:"last_at"`
	ModelRequest   *CoderModelRequest     `json:"model_request,omitempty"`

	modelDisplay string
}

// CoderModelRequest reports a saved owner request, never an applied change.
// The checked command is read-only and uses the board's authenticated root.
type CoderModelRequest struct {
	ActionID    string    `json:"action_id"`
	State       string    `json:"state"`
	Session     string    `json:"session"`
	Handle      string    `json:"handle"`
	Model       string    `json:"model"`
	Lead        string    `json:"lead"`
	Reason      string    `json:"reason,omitempty"`
	Thread      string    `json:"thread"`
	RequestedAt time.Time `json:"requested_at"`
	// CheckThread is the read-only thread command the page's Copy button
	// holds. It names the project by its identity token, never by a path.
	CheckThread string `json:"-"`
	// askedTrustDigest is the digest a refusal asked the owner to confirm.
	askedTrustDigest string
}

// CanChangeModel reports whether declared team facts permit a model request.
// Unknown roles, the coordinator, and team leads never become action targets.
// An empty choices slice can still show the explanatory no-model note.
func (row CoderRow) CanChangeModel() bool {
	return teamCoder(row.Role) && row.TeamLead != "" && row.ModelChoices != nil
}

// ChangeID is distinct for every exact session and coder. Hex fields keep
// session/handle separators from producing colliding DOM identifiers.
func (row CoderRow) ChangeID() string {
	return fmt.Sprintf("coder-change-%x-%x", []byte(row.Session), []byte(row.Handle))
}

// CoderModel is one declared launch alias and the actual model ids its team
// reported. Nil money is unknown, never a zero price. Unpriced tokens and
// lower bounds remain separate from known dollar amounts.
type CoderModel struct {
	Alias      string   `json:"alias"`
	ModelIDs   []string `json:"model_ids"`
	Used       int      `json:"coders"`
	Cost5h     *float64 `json:"cost_5h"`
	Cost5hKind string   `json:"cost_5h_kind,omitempty"`
	Unpriced5h int64    `json:"unpriced_tokens_5h"`
	Partial5h  bool     `json:"partial_5h"`
	Cost7d     *float64 `json:"cost_7d"`
	Cost7dKind string   `json:"cost_7d_kind,omitempty"`
	Unpriced7d int64    `json:"unpriced_tokens_7d"`
	Partial7d  bool     `json:"partial_7d"`
}

// coderWaitingQuestions reads the current owner-question obligations in the
// model.
func coderWaitingQuestions(m Model) map[usage.RosterKey]bool {
	waiting := map[usage.RosterKey]bool{}
	for _, ask := range m.Asks {
		if !ask.Human || ask.Kind != "question" || ask.OwnerReplied || ask.From.Project != "" || ask.From.Handle == "" {
			continue
		}
		waiting[usage.RosterKey{Session: ask.From.Session, Handle: ask.From.Handle}] = true
	}
	return waiting
}

// coderState keeps positive waiting evidence before unknown presence. A live
// seat with no activity is on; a missing activity is not a known state.
func coderState(seat TeamSeat, waits bool) (string, string) {
	if seat.State == StationOff {
		return "off", "off"
	}
	if waits || seat.State == StationDialog || seat.Activity != nil && seat.Activity.State == "waiting" {
		return "waits for you", "waits"
	}
	if seat.State == StationUnknown {
		return "unknown", "unknown"
	}
	if seat.Role == "" {
		return "unknown", "unknown"
	}
	if seat.Activity == nil {
		return "on", "on"
	}
	return seat.Activity.State, seat.Activity.State
}

func coderReadNotes(sources []SourceView) []string {
	var notes []string
	for _, source := range sources {
		label := ""
		switch source.Name {
		case "amq":
			label = "AMQ not fully read"
		case "amq-history":
			label = "Last messages not read"
		default:
			continue
		}
		if source.Status == StatusOK && !source.Partial && !source.ReadFailed {
			continue
		}
		detail := source.Detail
		if source.Coverage.Detail != "" {
			detail = source.Coverage.Detail
		}
		if detail = clean(detail); detail == "" {
			detail = "incomplete source coverage"
		}
		notes = append(notes, label+": "+detail+".")
	}
	return notes
}

// coderLastAt is a local clock time, with a date outside the snapshot's
// current local day. An unreadable time is missing.
func coderLastAt(last *CoderLastMessage, now time.Time) string {
	if last == nil {
		return ""
	}
	at, err := time.Parse(time.RFC3339Nano, last.At)
	if err != nil || at.IsZero() {
		return ""
	}
	local, today := at.Local(), now.Local()
	if local.Year() == today.Year() && local.YearDay() == today.YearDay() {
		return local.Format("15:04")
	}
	return local.Format("Jan 2, 15:04")
}

func coderText(value string) string {
	if strings.TrimSpace(value) == "" {
		return coderNotRecorded
	}
	return clean(value)
}

func (row CoderRow) ModelLabel() string {
	if row.modelDisplay != "" {
		return row.modelDisplay
	}
	return row.ModelAlias
}

func coderModelText(row CoderRow) string {
	alias := row.ModelLabel()
	if strings.TrimSpace(alias) == "" {
		alias = coderNotSet
	}
	text := clean(alias) + " / " + coderText(strings.Join(row.ModelIDs, ", "))
	if observed := observedModelText(row.ObservedModel); observed != "" {
		text += " / " + observed
	}
	return text
}

func coderLastText(row CoderRow) string {
	if row.Last == nil {
		return "none yet"
	}
	return coderText(row.Last.Subject) + " / " + coderText(row.LastAt)
}

// writeCoders uses the same facts as the server markup and JSON fields.
func writeCoders(b *strings.Builder, view CodersView) {
	b.WriteString("\n== Coders and models ==\n")
	for _, note := range view.ReadNotes {
		b.WriteString(clean(note) + "\n")
	}
	b.WriteString("Coder | Model | Team | State | Last message to its team lead\n")
	if len(view.Rows) == 0 {
		b.WriteString("  no open team has a coder\n")
	}
	for _, row := range view.Rows {
		fmt.Fprintf(b, "  %s | %s | %s | %s | %s\n", coderText(row.Handle), coderModelText(row), coderText(row.TeamName), coderText(row.State), coderLastText(row))
	}
	models := view.Models
	b.WriteString("Models\n")
	if len(models) == 0 {
		b.WriteString("  not recorded\n")
		return
	}
	b.WriteString("  Alias | Model ids | 5 h | 7 d | Used\n")
	for _, model := range models {
		used := "not in use"
		if model.Used > 0 {
			used = pluralize(model.Used, "coder")
		}
		fmt.Fprintf(b, "  %s | %s | %s | %s | %s\n", coderText(model.Alias), coderText(strings.Join(model.ModelIDs, ", ")), coderMoney(model.Cost5h, model.Partial5h), coderMoney(model.Cost7d, model.Partial7d), used)
	}
	b.WriteString("Model ids come from exact per-seat harness records. Costs combine recorded amounts and configured prices; + marks a lower bound.\n")
}

func coderFields(rows []CoderRow, models []CoderModel) map[string]any {
	if rows == nil {
		rows = []CoderRow{}
	}
	if models == nil {
		models = []CoderModel{}
	}
	return map[string]any{"coders": rows, "models": models}
}

func (s Snapshot) prepareCoders(m *Model) {
	records, recordErr := readTeamRecordsAt(s.BaseRoot, m.GeneratedAt)
	if s.BaseRoot == "" {
		recordErr = nil
	}
	view := readCoders(*m, readTeamWithRecords(m.Roster, m.Stations, m.Usage, "", records), s.Messages)
	recordFallback := false
	for i := range view.Rows {
		row := &view.Rows[i]
		key := usage.RosterKey{Session: row.Session, Handle: row.Handle}
		if observed, ok := s.ObservedModel(key, m.GeneratedAt); ok {
			row.ObservedModel = &observed
		}
		record, recorded := records[row.Session]
		if recordErr != nil || recorded && record.unreadable {
			row.modelDisplay = modelLabelText(row.ModelAlias)
			if row.modelDisplay == "" && row.ObservedModel != nil {
				row.modelDisplay = modelLabelText(row.ObservedModel.Model)
			}
			recordFallback = recordErr == nil
			continue
		}
		if m.UsageState == UsageOff {
			row.modelDisplay = modelLabelText(row.ModelAlias)
			continue
		}
		row.modelDisplay = DeclaredModelLabel(row.ModelAlias, row.ObservedModel)
	}
	if recordFallback {
		view.ReadNotes = append(view.ReadNotes, teamRecordFallbackNote)
	}
	if recordErr != nil {
		view.ReadNotes = append(view.ReadNotes, "Team model declarations not read")
		for i := range view.Rows {
			view.Rows[i].ModelChoices = nil
		}
	}
	if s.BaseRoot != "" {
		requests, err := (Store{BaseRoot: s.BaseRoot, Dir: filepath.Join(s.BaseRoot, "extensions", "board"), labelKey: s.labelKey}).readModelChanges()
		if err != nil {
			view.ReadNotes = append(view.ReadNotes, "Model requests not read")
			for i := range view.Rows {
				view.Rows[i].ModelChoices = nil
			}
		} else {
			attachModelRequests(view.Rows, requests)
		}
	}
	m.Coders = &view
}

func codersForFace(m Model) CodersView {
	view := CodersView{Rows: []CoderRow{}, Models: []CoderModel{}}
	if m.Coders != nil {
		view.Rows = append([]CoderRow(nil), m.Coders.Rows...)
		view.Models = m.Coders.Models
		view.ReadNotes = m.Coders.ReadNotes
	}
	if view.Rows == nil {
		view.Rows = []CoderRow{}
	}
	if view.Models == nil {
		view.Models = []CoderModel{}
	}
	return view
}

// readCoders maps the shared seat facts, never a second roster or usage
// projection. Coordinator is a separate org role. Every other declared role
// except lead is a coder; an empty role remains unknown. A lead exists only
// when the declaration is unique in its session.
func readCoders(m Model, teams TeamView, messages map[string]Message) CodersView {
	choices := coderModelChoices(teams)
	waiting := coderWaitingQuestions(m)
	links := map[usage.RosterKey]usage.RosterKey{}
	leads := map[string]usage.RosterKey{}
	modelUsage := indexCoderModels(m.Usage)
	launchGenerations := make(map[string]string, len(m.LaunchSessions))
	for _, sessionLaunch := range m.LaunchSessions {
		if sessionLaunch.Close != nil {
			launchGenerations[sessionLaunch.Name] = sessionLaunch.Close.Generation
		}
	}
	view := CodersView{Rows: []CoderRow{}, Models: []CoderModel{}, ReadNotes: coderReadNotes(m.Sources)}
	for _, team := range teams.Sessions {
		var lead usage.RosterKey
		leadCount := 0
		for _, seat := range team.Agents {
			if seat.Role == "lead" && seat.Handle != "" {
				lead = usage.RosterKey{Session: seat.Session, Handle: seat.Handle}
				leadCount++
			}
		}
		if leadCount == 1 {
			leads[team.Session] = lead
		}
		for _, seat := range team.Agents {
			if seat.Role != "" && !teamCoder(seat.Role) {
				continue
			}
			seat.Activity = currentHookActivity(seat.Activity, m.GeneratedAt, FreshnessWindow(m.Config))
			key := usage.RosterKey{Session: seat.Session, Handle: seat.Handle}
			state, class := coderState(seat, waiting[key])
			row := CoderRow{
				Session: seat.Session, Handle: seat.Handle, Role: seat.Role, Cwd: seat.Cwd,
				ModelAlias: seat.Model, TeamName: SessionLabel(team.Session), Generation: launchGenerations[team.Session],
				FloorState: seat.State, Activity: seat.Activity, Spend: seat.Spend,
				State: state, StateClass: class, StateWhy: seat.StateWhy,
			}
			if lead, ok := leads[team.Session]; ok {
				row.TeamLead = lead.Handle
				if row.Role != "" {
					row.ModelChoices = choices[team.Session]
				}
				links[key] = lead
			}
			if row.ModelChoices == nil {
				row.ModelChoices = []string{}
			}
			view.Rows = append(view.Rows, row)
		}
	}
	latest := lastCoderMessages(messages, links)
	for i := range view.Rows {
		row := &view.Rows[i]
		key := usage.RosterKey{Session: row.Session, Handle: row.Handle}
		row.ModelIDs = reportedCoderModels(modelUsage[key])
		if last, ok := latest[key]; ok {
			row.Last = &last
			row.LastAt = coderLastAt(row.Last, m.GeneratedAt)
		}
	}
	view.Models = coderModels(view.Rows, teams, modelUsage)
	return view
}

func coderMoney(cost *float64, partial bool) string {
	if cost == nil {
		return coderNotRecorded
	}
	text := dollars(*cost)
	if partial {
		text += "+"
	}
	return text
}

func indexCoderModels(view *UsageView) map[usage.RosterKey][]ModelUsage {
	out := map[usage.RosterKey][]ModelUsage{}
	if view == nil {
		return out
	}
	for _, account := range view.Accounts {
		for _, worker := range account.Workers {
			key := usage.RosterKey{Session: worker.Session, Handle: worker.Handle}
			out[key] = append(out[key], worker.Models...)
		}
	}
	return out
}

func reportedCoderModels(reported []ModelUsage) []string {
	set := map[string]bool{}
	for _, row := range reported {
		if row.Model != "" {
			set[row.Model] = true
		}
	}
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// pageModelChoice is one option of the model-change list: the declared alias
// it sends and its name in plain words.
type pageModelChoice struct{ Alias, Label string }

// PageChoices lists the declared models the seat can change to. When two
// declared aliases read the same in plain words, as opus and opus[1m] do,
// each name adds what sets it apart, such as "(1M context)" or "(Bedrock)".
// Names that still read the same add every part that sets them apart, such
// as the Bedrock region or the release date, and then the alias itself.
func (row CoderRow) PageChoices() []pageModelChoice {
	labels := make([]string, len(row.DeclaredModels))
	for i, model := range row.DeclaredModels {
		labels[i] = plainModelName(model.Alias)
	}
	first := func(alias string) string {
		if variants := modelVariants(alias); len(variants) > 0 {
			return variants[0]
		}
		return ""
	}
	every := func(alias string) string { return strings.Join(modelVariants(alias), ", ") }
	for _, apart := range []func(alias string) string{first, every, modelLabelText} {
		count := map[string]int{}
		for _, label := range labels {
			count[label]++
		}
		for i, model := range row.DeclaredModels {
			if extra := apart(model.Alias); count[labels[i]] > 1 && extra != "" {
				labels[i] = plainModelName(model.Alias) + " (" + extra + ")"
			}
		}
	}
	var choices []pageModelChoice
	for i, model := range row.DeclaredModels {
		if model.Alias != row.ModelAlias {
			choices = append(choices, pageModelChoice{Alias: model.Alias, Label: model.pageChoice(labels[i])})
		}
	}
	return choices
}

// pageChoice names a declared model in the model-change list in plain words:
// the alias label, then the plain name of each other model its team reported
// under it. The option value stays the alias.
func (model CoderModel) pageChoice(label string) string {
	own := plainModelName(model.Alias)
	var reported []string
	for _, id := range model.ModelIDs {
		if name := plainModelName(id); name != own && name != label && !slices.Contains(reported, name) {
			reported = append(reported, name)
		}
	}
	if len(reported) == 0 {
		return label
	}
	return label + " · " + strings.Join(reported, ", ")
}

func linkCoders(view *CodersView, canView func(string) bool) {
	for i := range view.Rows {
		row := &view.Rows[i]
		row.TeamHref = coderTeamHref(canView, row.Session)
	}
}

// coderTeamHref uses fragment-only links so they work below the token path
// and in a static HTML file. Hidden views never receive links.
func coderTeamHref(canView func(string) bool, session string) string {
	if canView == nil {
		return ""
	}
	if canView("team") {
		return "#" + teamSessionID(session)
	}
	return ""
}

// coderModelChoices exposes declared team aliases, not reported ids or
// configured prices. The server checks this same team again before dispatch.
func coderModelChoices(teams TeamView) map[string][]string {
	choices := map[string][]string{}
	for _, group := range teams.Sessions {
		seen := map[string]bool{}
		for _, seat := range group.Agents {
			if !teamCoder(seat.Role) && seat.Role != "lead" {
				continue
			}
			if seat.Model != "" && !seen[seat.Model] {
				seen[seat.Model] = true
				choices[group.Session] = append(choices[group.Session], seat.Model)
			}
		}
		sort.Strings(choices[group.Session])
		if choices[group.Session] == nil {
			choices[group.Session] = []string{}
		}
	}
	return choices
}

// nonCoderSeat reports a declared role that is not a coder, lead or coordinator.
func nonCoderSeat(role string) bool {
	return role != "" && role != "lead" && role != "coordinator" && !teamCoder(role)
}

func coderModels(rows []CoderRow, teams TeamView, usageBySeat map[usage.RosterKey][]ModelUsage) []CoderModel {
	used := map[string]int{}
	for _, row := range rows {
		used[row.ModelAlias]++
	}
	// Keep lead-only aliases, but not aliases outside coder roles.
	nonCoordinatorAliases := map[string]bool{}
	for _, team := range teams.Sessions {
		for _, seat := range team.Agents {
			if seat.Model != "" && seat.Role != "coordinator" && !nonCoderSeat(seat.Role) {
				nonCoordinatorAliases[seat.Model] = true
			}
		}
	}
	models := []CoderModel{}
	seen := map[string]bool{}
	for _, team := range teams.Sessions {
		for _, seat := range team.Agents {
			if seat.Model == "" || nonCoderSeat(seat.Role) || seen[seat.Model] || !nonCoordinatorAliases[seat.Model] {
				continue
			}
			seen[seat.Model] = true
			model := CoderModel{Alias: seat.Model, Used: used[seat.Model]}
			ids := map[string]bool{}
			var windows [2]Usage
			for _, teamWithAlias := range teams.Sessions {
				for _, member := range teamWithAlias.Agents {
					if member.Model != seat.Model || nonCoderSeat(member.Role) {
						continue
					}
					key := usage.RosterKey{Session: member.Session, Handle: member.Handle}
					for _, reported := range usageBySeat[key] {
						if reported.Model != "" {
							ids[reported.Model] = true
						}
						for _, row := range reported.Usage {
							window := -1
							switch row.Window {
							case usage.Window5h:
								window = 0
							case usage.Window7d:
								window = 1
							}
							if window >= 0 {
								addCoderCost(&windows[window], row)
							}
						}
					}
				}
			}
			model.ModelIDs = make([]string, 0, len(ids))
			for id := range ids {
				model.ModelIDs = append(model.ModelIDs, id)
			}
			sort.Strings(model.ModelIDs)
			model.Cost5h, model.Cost5hKind, model.Unpriced5h, model.Partial5h = coderCost(windows[0])
			model.Cost7d, model.Cost7dKind, model.Unpriced7d, model.Partial7d = coderCost(windows[1])
			models = append(models, model)
		}
	}
	return models
}

func addCoderCost(total *Usage, row Usage) {
	total.CostUSD = addCoderMoney(total.CostUSD, row.CostUSD)
	if total.CostKind == "" {
		total.CostKind = row.CostKind
	} else if row.CostKind != "" && total.CostKind != row.CostKind {
		// Dollar totals remain additive; a mixed basis has no one label.
		total.CostKind = "mixed"
	}
	total.Unpriced += row.Unpriced
	total.Partial = total.Partial || row.Partial
}

func coderCost(total Usage) (*float64, string, int64, bool) {
	return total.CostUSD, total.CostKind, total.Unpriced, total.Partial
}

func addCoderMoney(left, right *float64) *float64 {
	if left == nil && right == nil {
		return nil
	}
	sum := 0.0
	if left != nil {
		sum += *left
	}
	if right != nil {
		sum += *right
	}
	return &sum
}
