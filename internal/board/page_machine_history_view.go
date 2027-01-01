package board

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

type machineWindowChoice struct {
	Value, Label, Link string
	Selected           bool
}

type pageMachineRow struct {
	Name, Tokens, Cost string
	NoPrice            bool
}

type pageMachineMoney struct {
	Amount, NoPrice, Missing string
}

type pageMachineTeamSeat struct {
	ID, Handle, Role, Program string
	Cost, Subagent            pageMachineMoney
}

type pageMachineTeam struct {
	ID, Name, Meta, SeatCount string
	Cost                      pageMachineMoney
	Seats                     []pageMachineTeamSeat
}

type pageMachineProject struct {
	ID, Name, Tokens, Cost, CostBasis string
}

type pageMachineOther struct {
	Meta, Cost string
	Projects   []pageMachineProject
}

// pageMachineHistory is the machine part of the Usage page. Total is the
// dollar total, empty when the history has none; TotalText is the sentence
// beside it. Prices is the page's one prices sentence when the machine total
// carries it.
type pageMachineHost struct {
	Name, Status, Tokens, Cost string
	Alert                      bool
}

type pageMachineHistory struct {
	Visible, Enabled, ShowTotals            bool
	Total, TotalText, Tokens, Components    string
	Source, Status, Note, Pass, WindowLabel string
	Prices, Age, Publication                string
	ProjectCost                             pageMachineMoney
	Choices                                 []machineWindowChoice
	Models                                  []pageMachineRow
	Hosts                                   []pageMachineHost
	Scope, HostNote                         string
	HostWarnings                            []string
	Teams                                   []pageMachineTeam
	Other                                   pageMachineOther
	Projects                                []pageMachineProject
	FullLabel                               string
}

func machineWindowLabel(window string) string {
	switch window {
	case "5h":
		return "Last 5 h"
	case "30d":
		return "Last 30 d"
	case "all":
		return "All history"
	default:
		return "Last 7 d"
	}
}

func machineAge(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	switch {
	case seconds < 90:
		return strconv.FormatInt(seconds, 10) + " s"
	case seconds < 90*60:
		return strconv.FormatInt(int64(math.Round(float64(seconds)/60)), 10) + " min"
	default:
		return strconv.FormatInt(int64(math.Round(float64(seconds)/3600)), 10) + " h"
	}
}

func machineKindLabel(kind string) string {
	switch kind {
	case "list_price_equivalent":
		return "list-price equivalent"
	case "unpriced":
		return "unpriced"
	default:
		return "list-price equivalent"
	}
}

func machineMoney(cost *float64) string {
	if cost == nil {
		return "No price"
	}
	return dollars(*cost)
}

func machineTokens(n int64) string {
	switch {
	case n >= 1e9:
		return strconv.FormatFloat(float64(n)/1e9, 'f', 1, 64) + "B"
	case n >= 1e6:
		return strconv.FormatFloat(float64(n)/1e6, 'f', 1, 64) + "M"
	case n >= 1e3:
		return strconv.FormatInt(int64(math.Round(float64(n)/1e3)), 10) + "k"
	default:
		return strconv.FormatInt(n, 10)
	}
}

func machineMoneyWithUnpriced(cost *float64, unpriced int64) string {
	if cost == nil && unpriced > 0 {
		return machineTokens(unpriced) + " tokens with no price"
	}
	value := machineMoney(cost)
	if cost != nil && unpriced > 0 {
		value += " + " + machineTokens(unpriced) + " tokens with no price"
	}
	return value
}

func machineModelRows(rows []MachineHistoryModel) []pageMachineRow {
	out := make([]pageMachineRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, pageMachineRow{Name: clean(row.Model), Tokens: machineTokens(row.Tokens.Total),
			Cost: machineMoneyWithUnpriced(row.CostUSD, row.Unpriced), NoPrice: row.CostUSD == nil && row.Tokens.Total > 0})
	}
	return out
}

func machinePartCost(part MachineHistoryPart) string {
	if !part.Recorded || part.Tokens == nil || part.Unpriced == nil {
		return "No usage in this window."
	}
	return machineMoneyWithUnpriced(part.CostUSD, *part.Unpriced)
}

func machinePageMoney(part MachineHistoryPart) pageMachineMoney {
	if !part.Recorded || part.Unpriced == nil {
		return pageMachineMoney{Missing: "No usage in this window."}
	}
	money := pageMachineMoney{Amount: machineMoney(part.CostUSD)}
	if part.CostUSD == nil {
		money.Amount = ""
		money.Missing = "No price"
	}
	if *part.Unpriced > 0 {
		money.NoPrice = machineTokens(*part.Unpriced) + " tokens with no price"
		money.Missing = ""
	}
	return money
}

func machineSubagentMoney(part MachineHistoryPart) pageMachineMoney {
	if !part.Recorded || part.Unpriced == nil {
		// The transcript window has no counted subagent share. This is a
		// real zero, distinct from a missing whole-seat or machine total.
		return pageMachineMoney{Amount: "$0.00"}
	}
	return machinePageMoney(part)
}

func machineNonTeamProjectMoney(part MachineHistoryPart) pageMachineMoney {
	if !part.Recorded {
		// No counted current-project usage is a true group zero. The JSON
		// projection still keeps the unrecorded group's counters null.
		return pageMachineMoney{Amount: "$0.00"}
	}
	return machinePageMoney(part)
}

func machineNonTeamProjectCost(part MachineHistoryPart) string {
	if !part.Recorded {
		// No counted current-project usage is a true group zero. The JSON
		// projection still keeps the unrecorded group's counters null.
		return "$0.00"
	}
	return machinePartCost(part)
}

func machineTeamStates(roster []RosterSession, stations []Station) map[string]string {
	out := map[string]string{}
	for _, team := range readTeam(roster, stations, nil).Sessions {
	stateLoop:
		for _, wanted := range StationStates {
			for _, seat := range team.Agents {
				if seat.State == wanted {
					out[team.Session] = string(wanted)
					break stateLoop
				}
			}
		}
	}
	return out
}

func machineTeamPages(groups []MachineHistoryTeam, roster []RosterSession, stations []Station) []pageMachineTeam {
	out := make([]pageMachineTeam, 0, len(groups))
	states := machineTeamStates(roster, stations)
	for _, group := range groups {
		page := pageMachineTeam{ID: group.ID, Name: group.Name, Meta: states[group.Name], SeatCount: pluralize(group.SeatCount, "seat"), Cost: machinePageMoney(group.Usage), Seats: []pageMachineTeamSeat{}}
		for _, seat := range group.Seats {
			page.Seats = append(page.Seats, pageMachineTeamSeat{ID: seat.ID, Handle: seat.Handle, Role: seat.Role, Program: seat.Program,
				Cost: machinePageMoney(seat.Usage), Subagent: machineSubagentMoney(seat.Subagent)})
		}
		out = append(out, page)
	}
	return out
}

func machineProjectPages(rows []MachineHistoryProject) []pageMachineProject {
	out := make([]pageMachineProject, 0, len(rows))
	for _, project := range rows {
		out = append(out, pageMachineProject{ID: project.ID, Name: project.Label, Tokens: machineTokens(project.Tokens.Total) + " tokens",
			Cost: machineMoneyWithUnpriced(project.CostUSD, project.Unpriced), CostBasis: machineKindLabel(project.CostKind)})
	}
	return out
}

func machineHistoryFailureNote(history MachineHistory) string {
	var note strings.Builder
	if history.Stale && history.PublicationErrorCode == "" {
		note.WriteString("The usage history is late.")
	} else {
		note.WriteString("The newest usage history update failed.")
	}
	if history.MergeHasData() {
		note.WriteString(" The last good history is shown.")
	} else {
		note.WriteString(" No good history is saved yet.")
	}
	codes := append([]string{}, history.ErrorCodes...)
	if history.PublicationErrorCode != "" {
		codes = append(codes, history.PublicationErrorCode)
	}
	var causes []string
	for _, code := range machineHistoryErrorCodes(codes) {
		if cause := machineHistoryCauses[code]; cause != "" && !slices.Contains(causes, cause) {
			causes = append(causes, cause)
		}
	}
	if len(causes) > 0 {
		note.WriteString(" Cause: " + strings.Join(causes, "; ") + ".")
	}
	return note.String()
}

// pageTime is a time as a page shows it: "Dec 23, 02:17", local time.
func pageTime(t time.Time) string { return t.Local().Format("Jan 2, 15:04") }

// pageDay is a day as a page shows it: "Dec 8", with the year only when
// it is not the year of now.
func pageDay(day, now time.Time) string {
	if day.Year() != now.Year() {
		return day.Format("Jan 2, 2006")
	}
	return day.Format("Jan 2")
}

// pricesSentence is the Usage page's one sentence on prices, from the price
// list's "2006-01-02" date; none for a date it cannot read. The subline
// already says the dollars are list-price estimates, not a bill.
func pricesSentence(asOf string, now time.Time) string {
	day, err := time.Parse(time.DateOnly, strings.TrimSpace(asOf))
	if err != nil {
		return ""
	}
	return "List prices as of " + pageDay(day, now) + "."
}

// machinePassProblems names the last read's skipped records that are not
// zero, in plain words.
func machinePassProblems(pass MachineHistoryPass) string {
	var parts []string
	for _, p := range []struct {
		n    int
		what string
	}{
		{pass.UnknownVersionResponses, "replies in an unknown format"},
		{pass.MalformedRows, "broken rows"},
		{pass.ReadErrors, "files that could not be read"},
		{pass.OversizeRecords, "records too large to read"},
	} {
		if p.n > 0 {
			parts = append(parts, machineTokens(int64(p.n))+" "+p.what)
		}
	}
	return strings.Join(parts, ", ")
}

func buildMachineHistoryPage(m Model) pageMachineHistory {
	history := machineHistoryFields(m)
	selectedWindow := historyWindowInput(history.Window)
	page := pageMachineHistory{
		Visible: m.MachineHistory != nil || m.UsageState == UsageOff, Enabled: history.Enabled, WindowLabel: machineWindowLabel(selectedWindow),
		Status: history.State, ShowTotals: history.Enabled && history.MergeHasData(),
	}
	page.Models = machineModelRows(history.Models)
	page.Scope, page.HostWarnings = history.scope(), history.HostWarnings
	for _, host := range history.Hosts {
		row := pageMachineHost{Name: host.Host, Status: host.statusText(), Alert: host.Status != string(StatusOK)}
		row.Tokens, row.Cost = host.figures()
		page.Hosts = append(page.Hosts, row)
	}
	if len(page.Hosts) > 0 {
		page.HostNote = remoteLoginNote
	}
	page.Teams = machineTeamPages(history.Teams, m.Roster, m.Stations)
	page.ProjectCost = machineNonTeamProjectMoney(history.ProjectNotOnTeam)
	page.Other = pageMachineOther{Cost: machinePartCost(history.OtherOnMachine.Usage), Projects: machineProjectPages(history.OtherOnMachine.Projects)}
	if history.OtherOnMachine.Sessions != nil {
		page.Other.Meta = pluralize(*history.OtherOnMachine.Sessions, "session")
	}
	for _, choice := range []struct{ value, label string }{{"5h", "5 h"}, {"7d", "7 d"}, {"30d", "30 d"}, {"all", "All"}} {
		page.Choices = append(page.Choices, machineWindowChoice{Value: choice.value, Label: choice.label, Selected: choice.value == selectedWindow,
			Link: "?view=cost&history_window=" + choice.value + "#usage"})
	}
	// The figure is dollars, never a state word or a mark for a missing
	// total; the sentence beside it says what the dollars are. A history that
	// is still being read says so, with no stand-in for the total.
	switch {
	case !history.Enabled:
		page.TotalText = "Usage history is off in the board settings."
	case history.MergeHasData():
		lowerBound := history.lowerBound()
		page.TotalText = machineKindLabel(history.CostKind)
		if history.CostUSD != nil {
			page.Total = lowerBound + machineMoney(history.CostUSD)
		}
		if *history.UnpricedTokens > 0 {
			unpriced := machineTokens(*history.UnpricedTokens) + " tokens with no price"
			if history.CostUSD == nil {
				page.TotalText = unpriced
			} else {
				page.TotalText += ", " + unpriced
			}
		}
		page.Tokens = fmt.Sprintf("%s%s tokens", lowerBound, machineTokens(history.TokenTotal.Total))
		// The machine total carries the page's one prices sentence.
		page.Prices = pricesSentence(history.PricesAsOf, m.GeneratedAt)
		page.Components = fmt.Sprintf("%s input · %s output · %s cache reads · %s cache writes · %s fresh tokens.", machineTokens(history.TokenTotal.Input), machineTokens(history.TokenTotal.Output), machineTokens(history.TokenTotal.CacheRead), machineTokens(history.TokenTotal.CacheWrite), machineTokens(history.TokenTotal.Fresh))
	case history.State == "reading" || history.State == "pending":
		page.TotalText = "Reading the usage history. The machine total shows when the first read ends."
	case history.State == "failed" || history.State == "stale":
		page.TotalText = "No usage history is saved yet."
	default:
		page.TotalText = "No usage in this window."
	}
	switch history.State {
	case "failed", "stale":
		page.Note = machineHistoryFailureNote(history)
	case "partial":
		page.Note = "Some session files are not read yet, so these figures may be low."
	}
	if !history.unsaved && history.PublishedAt != nil && history.PublishedAgeSeconds != nil {
		page.Age = "Usage " + machineAge(*history.PublishedAgeSeconds) + " old"
		if history.Stale {
			page.Age += ", STALE"
		}
		page.Age += "."
	}
	var source, pass []string
	if history.SourceTime != nil {
		source = append(source, "History from "+pageTime(*history.SourceTime)+".")
	}
	if history.PublishedAt != nil {
		source = append(source, "Last update attempt: "+pageTime(*history.PublishedAt)+".")
	}
	page.Source = strings.Join(source, " ")
	if history.Pass.StartedAt != nil {
		pass = append(pass, "Started "+pageTime(*history.Pass.StartedAt)+".")
	}
	if history.Pass.FinishedAt != nil {
		pass = append(pass, fmt.Sprintf("Last read: %s files found, %s read, %s reused.",
			machineTokens(int64(history.Pass.FilesDiscovered)), machineTokens(int64(history.Pass.FilesRead)), machineTokens(int64(history.Pass.FilesReused))))
		if problems := machinePassProblems(history.Pass); problems != "" {
			pass = append(pass, "Skipped: "+problems+".")
		}
	}
	if len(history.Hourly) > 0 && history.Hourly[len(history.Hourly)-1].Partial {
		pass = append(pass, "The current hour is partial.")
	}
	if history.Full {
		page.FullLabel = "History index full: new sessions are not counted."
		pass = append(pass, fmt.Sprintf("%s files are not indexed.", machineTokens(int64(history.UnindexedFiles))))
	}
	if history.Pass.FinishedAt != nil {
		pass = append(pass, "Finished "+pageTime(*history.Pass.FinishedAt)+".")
	}
	page.Pass = strings.Join(pass, " ")
	if code := history.PublicationErrorCode; code != "" {
		page.Publication = "The newest usage history update failed: " + machineHistoryCauses[machineHistoryErrorCodes([]string{code})[0]] + "."
	} else if history.Stale {
		page.Publication = "The usage history is late: no update came within twice the usual time."
	}
	page.Projects = machineProjectPages(history.Projects)
	return page
}

// MergeHasData says a failed publication still has a usable retained result.
func (m MachineHistory) MergeHasData() bool {
	return m.TokenTotal != nil
}

// scope names what the totals count.
func (m MachineHistory) scope() string {
	if len(m.Hosts) > 0 {
		return "your computers"
	}
	return "this machine"
}

func (m MachineHistory) textTitle() string {
	if len(m.Hosts) > 0 {
		return "All your computers"
	}
	return "Whole machine"
}

func (m MachineHistory) lowerBound() string {
	if len(m.HostWarnings) > 0 {
		return "at least "
	}
	return ""
}

// figures are the tokens and the cost of the part, "—" when none was read.
func (h MachineHistoryHost) figures() (tokens, cost string) {
	switch part := h.Usage; {
	case part.Tokens == nil:
		return "—", "—"
	case part.Tokens.Total == 0:
		return "0", "$0.00"
	default:
		return machineTokens(part.Tokens.Total), machineMoneyWithUnpriced(part.CostUSD, *part.Unpriced)
	}
}

func (h MachineHistoryHost) statusText() string {
	text := h.Status
	if h.AgeSeconds != nil {
		text += ", " + machineAge(*h.AgeSeconds) + " old"
	}
	if h.Error != "" {
		text += " (" + h.Error + ")"
	}
	return text
}

func writeMachineHosts(b *strings.Builder, history MachineHistory) {
	if len(history.Hosts) == 0 {
		return
	}
	b.WriteString("  By computer, the part of the total:\n")
	for _, h := range history.Hosts {
		tokens, cost := h.figures()
		if h.Usage.Tokens != nil {
			tokens += " tokens; " + cost
		} else {
			tokens = "no reading"
		}
		fmt.Fprintf(b, "    %s: %s; %s\n", h.Host, tokens, h.statusText())
	}
	for _, warning := range append(slices.Clone(history.HostWarnings), remoteLoginNote) {
		fmt.Fprintf(b, "    %s\n", warning)
	}
}

func writeMachineHistory(b *strings.Builder, history MachineHistory) {
	if !history.Enabled {
		b.WriteString("Whole machine: history disabled\n")
		return
	}
	if !history.MergeHasData() {
		if history.unsaved {
			fmt.Fprintf(b, "%s, %s: %s; no history is saved yet, amq-board sync --watch collects it\n", history.textTitle(), machineWindowLabel(history.Window), history.State)
		} else {
			fmt.Fprintf(b, "%s, %s: no totals recorded; %s\n", history.textTitle(), machineWindowLabel(history.Window), history.State)
		}
		writeMachineHosts(b, history)
		writeMachinePublication(b, history)
		writeMachineFullWarning(b, history)
		return
	}
	lowerBound := history.lowerBound()
	fmt.Fprintf(b, "%s, %s: %s%s tokens; %s%s (%s); %s\n", history.textTitle(), machineWindowLabel(history.Window), lowerBound, machineTokens(history.TokenTotal.Total), lowerBound, machineMoneyWithUnpriced(history.CostUSD, *history.UnpricedTokens), machineKindLabel(history.CostKind), history.State)
	priceDate := history.PricesAsOf
	if priceDate == "" {
		priceDate = "unknown"
	}
	fmt.Fprintf(b, "  Prices as of %s; list-price equivalent, not billed\n", priceDate)
	b.WriteString("  Teams and sessions:\n")
	for _, team := range history.Teams {
		fmt.Fprintf(b, "    %s (%s): %s\n", team.Name, pluralize(team.SeatCount, "seat"), machinePartCost(team.Usage))
		if len(team.Seats) == 0 {
			b.WriteString("      No seats reported for this team.\n")
		}
		for _, seat := range team.Seats {
			metadata := []string{}
			if seat.Role != "" {
				metadata = append(metadata, seat.Role)
			}
			if seat.Program != "" {
				metadata = append(metadata, seat.Program)
			}
			subagent := ""
			if seat.Subagent.Recorded {
				subagent = "; subagent " + machineMoneyWithUnpriced(seat.Subagent.CostUSD, *seat.Subagent.Unpriced) + " of this seat (included)"
			}
			fmt.Fprintf(b, "      %s (%s): %s%s\n", seat.Handle, strings.Join(metadata, ", "), machinePartCost(seat.Usage), subagent)
		}
	}
	fmt.Fprintf(b, "    This project, not a team seat: %s\n", machineNonTeamProjectCost(history.ProjectNotOnTeam))
	sessions := ""
	if history.OtherOnMachine.Sessions != nil {
		sessions = " (" + pluralize(*history.OtherOnMachine.Sessions, "session") + ")"
	}
	fmt.Fprintf(b, "    Other on %s%s: %s\n", history.scope(), sessions, machinePartCost(history.OtherOnMachine.Usage))
	for _, project := range history.OtherOnMachine.Projects {
		fmt.Fprintf(b, "      %s: %s tokens; %s\n", project.Label, machineTokens(project.Tokens.Total), machineMoneyWithUnpriced(project.CostUSD, project.Unpriced))
	}
	b.WriteString("  By model:\n")
	if len(history.Models) == 0 {
		b.WriteString("    No model usage in this window.\n")
	}
	writeMachineModelRows(b, history.Models)
	if len(history.Projects) > 0 {
		b.WriteString("  By project:\n")
		for _, project := range history.Projects {
			fmt.Fprintf(b, "    %s: %s tokens; %s\n", project.Label, machineTokens(project.Tokens.Total), machineMoneyWithUnpriced(project.CostUSD, project.Unpriced))
		}
	}
	writeMachineHosts(b, history)
	b.WriteString("  History status:\n")
	fmt.Fprintf(b, "    input %s; output %s; cache reads %s; cache writes %s; fresh %s; unpriced %s\n",
		machineTokens(history.TokenTotal.Input), machineTokens(history.TokenTotal.Output), machineTokens(history.TokenTotal.CacheRead), machineTokens(history.TokenTotal.CacheWrite), machineTokens(history.TokenTotal.Fresh), machineTokens(*history.UnpricedTokens))
	fmt.Fprintf(b, "    pass: discovered %d; read %d; reused %d; bytes %d; unknown versions %d; malformed %d; read errors %d; oversized records %d\n",
		history.Pass.FilesDiscovered, history.Pass.FilesRead, history.Pass.FilesReused, history.Pass.BytesRead,
		history.Pass.UnknownVersionResponses, history.Pass.MalformedRows, history.Pass.ReadErrors, history.Pass.OversizeRecords)
	if history.Pass.FinishedAt != nil {
		fmt.Fprintf(b, "    pass finished: %s\n", history.Pass.FinishedAt.UTC().Format(time.RFC3339))
	}
	writeMachinePublication(b, history)
	writeMachineFullWarning(b, history)
}

func writeMachinePublication(b *strings.Builder, history MachineHistory) {
	if !history.unsaved && history.PublishedAt != nil && history.PublishedAgeSeconds != nil {
		status := ""
		if history.Stale {
			status = ", STALE"
		}
		fmt.Fprintf(b, "  Usage %s old%s\n", machineAge(*history.PublishedAgeSeconds), status)
	}
	switch history.PublicationErrorCode {
	case "history_write":
		b.WriteString("  publication error: history_write: history document write failed\n")
	case "cache_read":
		b.WriteString("  publication error: cache_read: history document or status unreadable\n")
	default:
		if history.Stale {
			b.WriteString("  publication overdue: no attempt within twice the publication cadence\n")
		}
	}
}

func writeMachineFullWarning(b *strings.Builder, history MachineHistory) {
	if history.Full {
		b.WriteString("  History index full: new sessions are not counted.\n")
	}
}

func writeMachineModelRows(b *strings.Builder, rows []MachineHistoryModel) {
	for _, row := range rows {
		noPrice := ""
		if row.CostUSD == nil && row.Tokens.Total > 0 {
			noPrice = " [No price]"
		}
		fmt.Fprintf(b, "    %s (%s)%s: %s tokens; cached %s; %s; unpriced %s\n",
			clean(row.Model), row.Harness, noPrice, machineTokens(row.Tokens.Total), machineTokens(row.Tokens.CacheRead), machineMoneyWithUnpriced(row.CostUSD, row.Unpriced), machineTokens(row.Unpriced))
	}
}
