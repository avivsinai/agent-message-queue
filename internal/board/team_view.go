package board

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// teamRecordSessions computes Team session candidates before launch state
// filters closed records. It includes declared teams and every record,
// including record-only teams, independent of station and usage evidence.
func teamRecordSessions(roster []RosterSession, records map[string]teamRecordFacts) map[string]bool {
	sessions := make(map[string]bool, len(records))
	for _, group := range readTeam(roster, nil, nil).Sessions {
		sessions[group.Session] = true
	}
	for session := range records {
		sessions[session] = true
	}
	return sessions
}

func launchTicketSessions(baseRoot string, roster []RosterSession) (map[string]bool, map[string]bool) {
	sessions := make(map[string]bool)
	unreadable := make(map[string]bool)
	for _, group := range roster {
		if group.Session == "" || fsq.ValidateHandle(group.Session) != nil {
			continue
		}
		handles := make(map[string]bool)
		for _, agent := range append(append([]RosterAgent(nil), group.Agents...), group.Quiet...) {
			if !agent.Human && agent.Role != "coordinator" {
				handles[agent.Handle] = true
			}
		}
		if len(handles) == 0 {
			continue
		}
		rootPath := filepath.Join(baseRoot, group.Session)
		identity, err := fsq.SnapshotDeliveryRoot(rootPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				unreadable[group.Session] = true
			}
			continue
		}
		root, err := fsq.OpenDeliveryRoot(rootPath, identity)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				unreadable[group.Session] = true
			}
			continue
		}
		valid, failed := false, false
		for handle := range handles {
			_, err := launch.LoadExecutionTicket(root, handle)
			switch {
			case err == nil:
				valid = true
			case !errors.Is(err, os.ErrNotExist):
				failed = true
			}
		}
		_ = root.Close()
		if failed {
			unreadable[group.Session] = true
		} else if valid {
			sessions[group.Session] = true
		}
	}
	return sessions, unreadable
}

func teamSessionClosed(record teamRecordFacts, hasRecord bool, launchView sessionLaunchView) bool {
	if hasRecord {
		return record.closed
	}
	return launchView.CloseOutcome == "closed" || launchView.CloseOutcome == "already_closed"
}

// fillTeam gives the Team face the same seat facts Coders use. Mission comes
// from the verified conversation; optional record and body failures stay local.
func (s Snapshot) fillTeam(m *Model) {
	s.fillTeamWithAdmissionSources(m, harnessidentity.ExecListCurrentFor, launch.InspectHolder)
}

func (s Snapshot) fillTeamWithAdmissionSources(m *Model, read execRecordReader, inspect execHolderInspector) {
	home, _ := os.UserHomeDir()
	records, err := readTeamRecordsAt(s.BaseRoot, m.GeneratedAt)
	seats := readTeamWithRecords(m.Roster, m.Stations, m.Usage, home, records)
	admission := readTeamAdmissionWithSources(s.BaseRoot, s.baseRootInput, m.Roster, records, read, inspect)
	candidates := admission.sessions
	rosterSeats := make(map[usage.RosterKey]bool)
	for _, group := range m.Roster {
		for _, agent := range append(append([]RosterAgent(nil), group.Agents...), group.Quiet...) {
			rosterSeats[usage.RosterKey{Session: agent.Session, Handle: agent.Handle}] = true
		}
	}
	sessionIndex := make(map[string]int, len(seats.Sessions))
	projectedSeats := make(map[usage.RosterKey]bool)
	for i, session := range seats.Sessions {
		sessionIndex[session.Session] = i
		for _, seat := range session.Agents {
			projectedSeats[usage.RosterKey{Session: seat.Session, Handle: seat.Handle}] = true
		}
	}
	for _, seat := range seats.NotOnTeam {
		projectedSeats[usage.RosterKey{Session: seat.Session, Handle: seat.Handle}] = true
	}
	// The shared projection drops unmeasured role-less seats. Recover only
	// exact nonhuman roster seats backed by an open readable record, a
	// validated launch ticket, or a live coop-exec process record.
	for _, group := range m.Roster {
		for _, agent := range append(append([]RosterAgent(nil), group.Agents...), group.Quiet...) {
			key := usage.RosterKey{Session: agent.Session, Handle: agent.Handle}
			record, recorded := records[agent.Session]
			if recorded && (record.closed || record.unreadable) {
				continue
			}
			if agent.Human || agent.Role != "" || projectedSeats[key] || (!recorded && !admission.launched[agent.Session] && !admission.coopExec[agent.Session]) {
				continue
			}
			seat := TeamSeat{Session: agent.Session, Handle: agent.Handle, Cwd: teamCwd(agent.Cwd, home), Model: agent.Model, Harness: agent.Harness, State: StationOff, StateWhy: "no recent seat evidence"}
			if model, declared := record.models[key]; declared {
				seat.Model = model
			}
			i, exists := sessionIndex[agent.Session]
			if !exists {
				i = len(seats.Sessions)
				sessionIndex[agent.Session] = i
				seats.Sessions = append(seats.Sessions, TeamSession{Session: agent.Session, Agents: []TeamSeat{}})
			}
			seats.Sessions[i].Agents = append(seats.Sessions[i].Agents, seat)
			projectedSeats[key] = true
		}
	}
	// Team-only recovery: a record keeps its exact role-less roster seats on
	// Team. The launch check below decides closed-record eligibility. Coders
	// keeps its separate projection unchanged.
	notOnTeam := make([]TeamSeat, 0, len(seats.NotOnTeam))
	for _, seat := range seats.NotOnTeam {
		key := usage.RosterKey{Session: seat.Session, Handle: seat.Handle}
		if candidates[seat.Session] && seat.Role == "" && rosterSeats[key] {
			i, exists := sessionIndex[seat.Session]
			if !exists {
				i = len(seats.Sessions)
				sessionIndex[seat.Session] = i
				seats.Sessions = append(seats.Sessions, TeamSession{Session: seat.Session, Agents: []TeamSeat{}})
			}
			seats.Sessions[i].Agents = append(seats.Sessions[i].Agents, seat)
			continue
		}
		notOnTeam = append(notOnTeam, seat)
	}
	seats.NotOnTeam = notOnTeam
	var recordOnly []string
	for session := range candidates {
		if _, exists := sessionIndex[session]; !exists {
			recordOnly = append(recordOnly, session)
		}
	}
	slices.Sort(recordOnly)
	for _, session := range recordOnly {
		seats.Sessions = append(seats.Sessions, TeamSession{Session: session, Agents: []TeamSeat{}})
	}
	var members []teamMemberRef
	for _, session := range seats.Sessions {
		for _, seat := range session.Agents {
			members = append(members, teamMemberRef{Session: seat.Session, Handle: seat.Handle, Role: seat.Role})
		}
	}
	// A coordinator outside a team belongs to Not on a team, not a member
	// card. Preserve its declared role for conversation and Mission routing.
	for _, group := range m.Roster {
		for _, agent := range append(append([]RosterAgent(nil), group.Agents...), group.Quiet...) {
			if !agent.Human && agent.Role == "coordinator" {
				members = append(members, teamMemberRef{Session: agent.Session, Handle: agent.Handle, Role: agent.Role})
			}
		}
	}
	out := TeamViewPage{Sessions: make([]TeamSessionPage, 0, len(seats.Sessions)), recordsPresent: len(records) > 0, coopExecSeats: admission.coopExecSeats, ExecStoreReadError: admission.execStoreUnreadable}
	out.ownerWaiting, out.ownerReviews = teamOwnerAsks(s, m.Asks)
	if err != nil {
		out.RecordReadError = true
		m.TeamPage = out
		return
	}
	requests, requestErr := s.readModelChanges()
	out.ModelRequestReadError = requestErr != nil
	choices := coderModelChoices(seats)
	modelUsage := indexCoderModels(m.Usage)
	publishedLeads := publishedLeadHandles(*m)
	launches := make(map[string]SessionInfo, len(m.LaunchSessions))
	for _, launch := range m.LaunchSessions {
		launches[launch.Name] = launch
	}
	for _, group := range seats.Sessions {
		for i, seat := range group.Agents {
			key := usage.RosterKey{Session: seat.Session, Handle: seat.Handle}
			_, recorded := records[seat.Session]
			if admission.coopOnly(seat.Session, recorded) && !admission.coopExecSeats[key] && seat.State == StationOff && seat.StateWhy == "no recent seat evidence" {
				group.Agents[i].State = StationNotMeasured
				group.Agents[i].StateWhy = "no live coop exec record"
			}
		}
		// The shared seat projection owns member classification. A coordinator
		// remains routing evidence, not an extra team member or coder card.
		var teamSeats []TeamSeat
		for _, seat := range group.Agents {
			if seat.Role != "coordinator" {
				teamSeats = append(teamSeats, seat)
			}
		}
		record, hasRecord := records[group.Session]
		launchView := sessionLaunchView{LeadHandle: publishedLeads[group.Session]}
		if launch, ok := launches[group.Session]; ok {
			applyLaunchState(&launchView, launch, m.Conversations)
		}
		closed := teamSessionClosed(record, hasRecord, launchView)
		if closed && launchView.ResumeAction == nil {
			continue
		}
		conversation := readTeamConversation(s, group.Session, members, m.Asks)
		agents := teamAgentFaces(teamSeats, m.GeneratedAt, FreshnessWindow(m.Config))
		for i := range agents {
			agents[i].Waiting = conversation.waitingFor(group.Session, agents[i].Handle)
			agents[i].reviews = conversation.reviewsFor(group.Session, agents[i].Handle)
		}
		// Without a readable record the page names the project folder, as the
		// page header does. The CLI and JSON keep the queue root's folder name.
		repo, pageRepo := teamRepoLabel(m.Project, s.BaseRoot), projectLabel(m.Project, m.Dir)
		if hasRecord && !record.unreadable {
			repo, pageRepo = record.repo, record.repo
		}
		page := TeamSessionPage{
			Session: group.Session, ID: teamSessionID(group.Session), Name: SessionLabel(group.Session),
			Repo: repo, pageRepo: pageRepo, Created: record.created, RecordReadError: record.unreadable,
			Agents: agents, Mission: conversation.Mission, Conversation: conversation,
			Closed: closed, rosterOnly: admission.rosterOnly(group.Session, hasRecord), launchUnreadable: admission.launchUnreadable[group.Session] && !hasRecord, sessionLaunchView: launchView,
		}
		if record.unreadable {
			page.recordReadNote = teamRecordFallbackNote
		}
		sources := m.Sources
		if page.launchUnreadable {
			sources = slices.Clone(m.Sources)
			sources = append(sources, SourceView{Name: "amq-history", Status: StatusDegraded,
				Detail: "launch ticket for " + group.Session + " could not be read"})
		}
		fillTeamReadErrors(&page, sources, conversation.BodyReadError, s.BaseRoot, home)
		if !closed && !record.unreadable && conversation.LeadCount == 1 {
			for i := range page.Agents {
				if page.Agents[i].Role == "lead" && page.Agents[i].Handle == conversation.Lead {
					page.LeadSession = &page.Agents[i]
					if group.Session != "" {
						page.OwnerSendSession, page.OwnerSendHandle = group.Session, conversation.Lead
					}
					break
				}
			}
		}
		generation := ""
		if sessionLaunch, ok := launches[group.Session]; ok && sessionLaunch.Close != nil {
			generation = sessionLaunch.Close.Generation
		}
		attachTeamModelChanges(&page, choices[group.Session], coderModels(nil, TeamView{Sessions: []TeamSession{group}}, modelUsage),
			modelUsage, requests, requestErr != nil, generation)
		out.Sessions = append(out.Sessions, page)
	}
	for i := range out.Sessions {
		for j := range out.Sessions[i].Agents {
			key := usage.RosterKey{Session: out.Sessions[i].Session, Handle: out.Sessions[i].Agents[j].Handle}
			if observed, ok := s.ObservedModel(key, m.GeneratedAt); ok {
				out.Sessions[i].Agents[j].ObservedModel = &observed
			}
		}
		updateSeatModelLabels(&out.Sessions[i], m.UsageState)
	}
	// Sessions leaves coordinators out, so the chart root needs its own label.
	out.coordinatorLabels = map[teamOrgSeatKey]teamAgentFace{}
	for _, group := range m.Roster {
		for _, agent := range append(append([]RosterAgent(nil), group.Agents...), group.Quiet...) {
			if agent.Human || agent.Role != "coordinator" {
				continue
			}
			reported := modelUsage[usage.RosterKey{Session: agent.Session, Handle: agent.Handle}]
			face := teamAgentFace{Handle: agent.Handle, Model: agent.Model, ModelIDs: reportedCoderModels(reported)}
			if observed, ok := s.ObservedModel(usage.RosterKey{Session: agent.Session, Handle: agent.Handle}, m.GeneratedAt); ok {
				face.ObservedModel = &observed
			}
			page := TeamSessionPage{RecordReadError: records[agent.Session].unreadable, Agents: []teamAgentFace{face}}
			updateSeatModelLabels(&page, m.UsageState)
			out.coordinatorLabels[teamOrgSeatKey{session: agent.Session, handle: agent.Handle}] = page.Agents[0]
		}
	}
	m.TeamPage = out
	m.TeamPage.Org = buildTeamOrg(*m)
}

const teamRecordFallbackNote = "Team record unreadable; showing roster models without declaration status."

func updateSeatModelLabels(page *TeamSessionPage, usageState string) {
	for i := range page.Agents {
		agent := &page.Agents[i]
		// The page names the model the seat reports: the native observation,
		// else the models its usage reports, in the JSON order.
		reported := agent.ModelIDs
		if agent.ObservedModel != nil {
			reported = []string{agent.ObservedModel.Model}
		}
		if page.RecordReadError || usageState == UsageOff {
			agent.modelDisplay = modelLabelText(agent.Model)
			if agent.modelDisplay == "" && agent.ObservedModel != nil {
				agent.modelDisplay = modelLabelText(agent.ObservedModel.Model)
			}
			agent.pageModel = plainModelName(agent.Model)
			if agent.pageModel == "" && len(reported) > 0 {
				agent.pageModel = plainModelName(reported[0])
			}
			continue
		}
		agent.modelDisplay = DeclaredModelLabel(agent.Model, agent.ObservedModel)
		agent.pageModel = pageModelText(agent.Model, reported)
	}
}

func (s Snapshot) readModelChanges() ([]CoderModelRequest, error) {
	if s.BaseRoot == "" {
		return []CoderModelRequest{}, nil
	}
	store := Store{BaseRoot: s.BaseRoot, Dir: filepath.Join(s.BaseRoot, "extensions", "board"), labelKey: s.labelKey}
	return store.readModelChanges()
}

// attachTeamModelChanges reuses the Coders action and model catalogue.
// Neither the page nor a reported model id defines a new permitted alias.
func attachTeamModelChanges(page *TeamSessionPage, choices []string, catalogue []CoderModel,
	modelUsage map[usage.RosterKey][]ModelUsage, requests []CoderModelRequest, unavailable bool, generation string) {
	allowed := make(map[string]bool, len(choices))
	for _, alias := range choices {
		allowed[alias] = true
	}
	var declared []CoderModel
	for _, model := range catalogue {
		if allowed[model.Alias] {
			declared = append(declared, model)
		}
	}
	for i := range page.Agents {
		agent := &page.Agents[i]
		key := usage.RosterKey{Session: page.Session, Handle: agent.Handle}
		agent.ModelIDs = reportedCoderModels(modelUsage[key])
		if unavailable || !teamCoder(agent.Role) || page.OwnerSendHandle == "" {
			continue
		}
		row := CoderRow{Session: page.Session, Handle: agent.Handle, Role: agent.Role,
			ModelAlias: agent.Model, ModelIDs: agent.ModelIDs, TeamLead: page.OwnerSendHandle,
			ModelChoices: append([]string{}, choices...), DeclaredModels: declared, Generation: generation}
		rows := []CoderRow{row}
		attachModelRequests(rows, requests)
		agent.ModelRequest = rows[0].ModelRequest
		agent.ModelChange = &rows[0]
	}
}

// teamReadFailure refuses an unavailable tool that was never read. A
// degraded or explicitly failed read retains that source's own detail.
func teamReadFailure(source SourceView) bool {
	return source.Status == StatusDegraded || source.ReadFailed
}

func teamSafeErrorDetail(detail, baseRoot, home string) string {
	detail = clean(detail)
	if baseRoot != "" {
		detail = strings.ReplaceAll(detail, baseRoot, "[project root]")
	}
	if home != "" && home != string(filepath.Separator) {
		detail = strings.ReplaceAll(detail, home, "~")
	}
	detail = teamMaskText(detail)
	detail, _ = teamClipRunes(detail, 600)
	return detail
}

func teamSourceErrors(sources []SourceView, names map[string]bool, baseRoot, home string) []string {
	var errors []string
	for _, source := range sources {
		if !names[source.Name] || !teamReadFailure(source) {
			continue
		}
		detail := source.Detail
		if detail == "" {
			detail = source.Coverage.Detail
		}
		if detail = teamSafeErrorDetail(detail, baseRoot, home); detail != "" {
			errors = append(errors, detail)
		}
	}
	return errors
}

// fillTeamReadErrors keeps each reader's detail with its own consequence.
// Hook activity has no separate source status in the model, so it cannot add
// a truthful fourth line or borrow the presence failure as its own.
func fillTeamReadErrors(page *TeamSessionPage, sources []SourceView, bodyReadError bool, baseRoot, home string) {
	page.QuestionErrors = teamSourceErrors(sources, map[string]bool{"amq": true}, baseRoot, home)
	page.ThreadErrors = teamSourceErrors(sources, map[string]bool{"amq-history": true}, baseRoot, home)
	page.PresenceErrors = teamSourceErrors(sources, map[string]bool{"amq": true}, baseRoot, home)
	if bodyReadError {
		page.ThreadErrors = append(page.ThreadErrors, "message evidence could not be verified")
	}
}

// projectLabel is the only public fallback for an unnamed project. Raw
// directories stay private; labels never expose a hierarchy or native ID.
func projectLabel(project, root string) string {
	if name := strings.TrimSpace(project); name != "" {
		if filepath.IsAbs(name) {
			return projectLabel("", name)
		}
		return clean(name)
	}
	if root == "" {
		return ""
	}
	base := filepath.Base(filepath.Clean(root))
	if base == "." || base == string(filepath.Separator) {
		return ""
	}
	home, _ := os.UserHomeDir()
	return clean(teamCwd(root, home))
}

func teamRepoLabel(project, root string) string {
	return projectLabel(project, root)
}

func openTeamSessions(sessions []TeamSessionPage) []TeamSessionPage {
	open := make([]TeamSessionPage, 0, len(sessions))
	for _, session := range sessions {
		if !session.Closed {
			open = append(open, session)
		}
	}
	return open
}

// noChartTeams are the open teams that have no chart: no team record, launch
// ticket or live coop process admits them. They stay teams in the menu, on
// their own page, in the List and in the summary.
func noChartTeams(sessions []TeamSessionPage) []TeamSessionPage {
	var out []TeamSessionPage
	for _, session := range openTeamSessions(sessions) {
		if session.rosterOnly {
			out = append(out, session)
		}
	}
	return out
}

func teamViewFields(m Model) map[string]any {
	fields := map[string]any{"teams": openTeamSessions(m.TeamPage.Sessions)}
	if m.TeamPage.Org != nil {
		fields["org"] = m.TeamPage.Org
	}
	return fields
}
