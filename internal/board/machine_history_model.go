package board

import (
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

const machineHistoryStaleAfter = 2 * usage.HistoryPublishInterval

type machineHistoryPublicationInfo struct {
	at        time.Time
	errorCode string
}

func machineHistoryWindow(m Model) string {
	if validMachineHistoryWindow(m.historyWindow) {
		return m.historyWindow
	}
	return defaultHistoryWindow
}

func emptyMachineHistory(window string) MachineHistory {
	return MachineHistory{
		Enabled: false, State: "disabled", Window: window,
		Hourly: []MachineHistoryHour{}, Models: []MachineHistoryModel{},
		Projects: []MachineHistoryProject{}, Seats: []MachineHistorySeat{}, Other: []MachineHistorySeat{}, Teams: []MachineHistoryTeam{},
		OtherOnMachine: MachineHistoryOther{Projects: []MachineHistoryProject{}},
		Pass:           MachineHistoryPass{State: "disabled", ErrorCodes: []string{}}, ErrorCodes: []string{},
	}
}

func machineHistoryForModel(m Model, window string) MachineHistory {
	if m.MachineHistoryData == nil {
		return emptyMachineHistory(window)
	}
	view := joinedMachineHistory(m, window)
	if m.Usage != nil {
		view.PricesAsOf = m.Usage.PricesAsOf
	}
	view.Pass.ErrorCodes = append(view.Pass.ErrorCodes, m.MachineHistoryData.ErrorCodes...)
	view.ErrorCodes = machineHistoryErrorCodes(view.Pass.ErrorCodes)
	for _, code := range m.MachineHistoryData.ErrorCodes {
		if code == "cache_read" || code == "collection_error" || code == "merge_error" {
			view.State = "failed"
		}
	}
	markMachineHistoryFreshness(m, &view)
	return view
}

// HistoryFacts returns only the parts of a projection that attribute and date
// the saved machine history. A reader whose message evidence failed can serve
// them, because no request, card or message text comes with them. The result
// names no publication, so every face marks it stale and claims no health.
func HistoryFacts(m Model) Model {
	out := Model{
		Config: m.Config, GeneratedAt: m.GeneratedAt, Version: m.Version,
		Dir: m.Dir, Project: m.Project,
		Roster: m.Roster, Stations: m.Stations, Conversations: m.Conversations,
		Usage: m.Usage, UsageState: m.UsageState,
		labelKey: m.labelKey, usageMeasuredAt: m.usageMeasuredAt,
	}
	MarkStale(&out)
	return out
}

// WithMachineHistorySnapshot attaches a locally published history view.
// The snapshot is immutable after attachment, and always stays out of the
// serialized project model. Only the safe projection is serialized.
func WithMachineHistorySnapshot(m Model, snapshot *usage.HistoryViewSnapshot) Model {
	m.MachineHistoryData = snapshot
	m.historyReadFailure = false
	m.historyPublication = machineHistoryPublicationInfo{}
	if m.UsageState == UsageOff {
		history := emptyMachineHistory(machineHistoryWindow(m))
		m.MachineHistoryData, m.MachineHistory = nil, &history
		return m
	}
	if snapshot == nil {
		m.MachineHistory = nil
		return m
	}
	history := machineHistoryForModel(m, machineHistoryWindow(m))
	m.MachineHistory = &history
	return m
}

// WithMachineHistoryWindow projects the already loaded merge in another
// window. It does not read the index, records, prices, or process state.
func WithMachineHistoryWindow(m Model, window string) Model {
	window = NormalizeHistoryWindow(window)
	if window == "" {
		window = defaultHistoryWindow
	}
	m.historyWindow = window
	if snapshot := m.MachineHistoryData; snapshot != nil {
		history := machineHistoryForModel(m, window)
		m.MachineHistory = &history
	} else if m.MachineHistory != nil {
		history := remoteOnlyHistory(m, *m.MachineHistory, window)
		m.MachineHistory = &history
	}
	markMachineHistoryFreshness(m, m.MachineHistory)
	return m
}

// WithMachineHistoryStatus attaches availability without fabricating a pass.
// A read failure retains an already verified merge when one is available.
func WithMachineHistoryStatus(m Model, enabled, failed bool) Model {
	m.historyReadFailure = failed && enabled
	if failed && enabled && m.MachineHistoryData != nil {
		savedPublication := m.historyPublication
		previous := *m.MachineHistoryData
		previous.ErrorCodes = append([]string{}, previous.ErrorCodes...)
		if !containsString(previous.ErrorCodes, "collection_error") {
			previous.ErrorCodes = append(previous.ErrorCodes, "collection_error")
		}
		m = WithMachineHistorySnapshot(m, &previous)
		m.historyPublication = savedPublication
		m.historyReadFailure = true
		markMachineHistoryFreshness(m, m.MachineHistory)
		return m
	}
	m.MachineHistoryData = nil
	history := emptyMachineHistory(machineHistoryWindow(m))
	if enabled {
		// A later publication-status failure does not make a missing view exist.
		history.unsaved = !failed || (m.MachineHistory != nil && m.MachineHistory.unsaved)
		history.Enabled, history.State, history.Pass.State = true, "reading", "reading"
		if failed {
			history.State, history.Pass.State = "failed", "failed"
			history.ErrorCodes = []string{"collection_error"}
			history.Pass.ErrorCodes = []string{"collection_error"}
		}
		history = remoteOnlyHistory(m, history, history.Window)
	}
	m.MachineHistory = &history
	markMachineHistoryFreshness(m, m.MachineHistory)
	return m
}

// remoteOnlyHistory shows the readings of the other computers while this
// computer has no saved history. The state stays the one of this computer.
func remoteOnlyHistory(m Model, history MachineHistory, window string) MachineHistory {
	history.Window = window
	if !history.Enabled || len(m.RemoteUsage) == 0 {
		return history
	}
	joined := joinedMachineHistory(m, window)
	joined.State, joined.Pass, joined.ErrorCodes, joined.unsaved = history.State, history.Pass, history.ErrorCodes, history.unsaved
	joined.Hosts[0].Status = history.State
	return joined
}

// WithMachineHistoryPublication attaches validated publication metadata and
// advances SourceTime to a healthy newer publication.
// The source document remains the authority for tokens and prices.
func WithMachineHistoryPublication(m Model, at time.Time, errorCode string) Model {
	m.historyPublication = machineHistoryPublicationInfo{at: at.UTC(), errorCode: errorCode}
	if m.MachineHistoryData != nil {
		if errorCode == "" && !m.historyReadFailure && at.After(m.MachineHistoryData.SourceTime) {
			joined := *m.MachineHistoryData
			joined.SourceTime = at.UTC()
			m.MachineHistoryData = &joined
		}
		history := machineHistoryForModel(m, machineHistoryWindow(m))
		m.MachineHistory = &history
	} else if m.MachineHistory == nil && m.UsageState != UsageOff {
		m = WithMachineHistoryStatus(m, true, false)
	}
	markMachineHistoryFreshness(m, m.MachineHistory)
	return m
}

func markMachineHistoryFreshness(m Model, history *MachineHistory) {
	if history == nil || !history.Enabled {
		return
	}
	// A failed attempt says when the retained data was published, not when
	// the failed write happened. Keep its attempt time separately for diagnostics.
	at := history.SourceTime
	if !m.historyPublication.at.IsZero() && m.historyPublication.errorCode == "" && !m.historyReadFailure {
		at = machineHistoryTime(m.historyPublication.at)
	}
	history.PublishedAt = at
	if !m.historyPublication.at.IsZero() {
		history.PublishedAt = machineHistoryTime(m.historyPublication.at)
	}
	history.PublishedAgeSeconds = nil
	history.PublicationErrorCode = m.historyPublication.errorCode
	if m.historyReadFailure && history.PublicationErrorCode == "" {
		history.PublicationErrorCode = "cache_read"
	}
	history.Stale = m.historyReadFailure || m.historyPublication.errorCode != ""
	if at == nil {
		return
	}
	seconds := max(0, int64(m.GeneratedAt.Sub(*at)/time.Second))
	history.PublishedAgeSeconds = &seconds
	overdue := m.GeneratedAt.Sub(*at) > machineHistoryStaleAfter
	history.Stale = history.Stale || overdue
	if history.Stale && (history.MergeHasData() || overdue) {
		history.State = "stale"
	} else if history.Stale && !history.MergeHasData() && history.State == "reading" {
		history.State = "failed"
	}
}

func machineHistoryFields(m Model) MachineHistory {
	if m.MachineHistory != nil {
		return *m.MachineHistory
	}
	return machineHistoryForModel(m, machineHistoryWindow(m))
}
