package board

import (
	"encoding/json"
	"time"
)

type viewCard struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Stage     Stage     `json:"stage"`
	Owners    []Owner   `json:"owners"`
	WaitsOn   []Owner   `json:"waits_on"`
	Actions   []Action  `json:"actions,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// namedCards follows the view's order, including Flow's forge-only and historical cards.
func namedCards(m Model, ids []string) []viewCard {
	cards := m.FlowCards()
	out := make([]viewCard, 0, len(ids))
	for _, id := range ids {
		if c, ok := cards[id]; ok {
			out = append(out, viewCard{ID: c.ID, Title: c.Title, Stage: c.Stage, Owners: c.Owners, WaitsOn: c.WaitsOn, Actions: c.Actions, UpdatedAt: c.UpdatedAt})
			delete(cards, id)
		}
	}
	return out
}

type viewRequest struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Subject string   `json:"subject"`
	From    string   `json:"from"`
	To      []string `json:"to"`
	Created string   `json:"created"`
	ReplyBy string   `json:"reply_by,omitempty"`
}

// viewDecision is the machine-facing row. It deliberately excludes Inbox
// actions, root-qualified keys, rendered ages and duplicate field names.
type viewDecision struct {
	ID         string   `json:"id"`
	Subject    string   `json:"subject"`
	From       string   `json:"from"`
	Text       string   `json:"text"`
	Door       string   `json:"door,omitempty"`
	State      string   `json:"state"`
	Created    string   `json:"created"`
	Refs       []string `json:"refs"`
	Options    []string `json:"options"`
	NotTaken   []string `json:"not_taken"`
	AnsweredAt string   `json:"answered_at,omitempty"`
}

func viewDecisionRecord(row DecisionRecord) viewDecision {
	options := make([]string, 0, len(row.Options))
	for _, option := range row.Options {
		options = append(options, option.Label)
	}
	return viewDecision{
		ID: row.MessageID, Subject: row.Subject, From: row.From, Text: row.Text,
		Door: row.Door, State: row.State, Created: row.Created,
		Refs: append([]string{}, row.Refs...), Options: options,
		NotTaken: append([]string{}, row.NotTaken...), AnsweredAt: row.AnsweredAt,
	}
}

func (r DecisionRecord) MarshalJSON() ([]byte, error) {
	return json.Marshal(viewDecisionRecord(r))
}

func costViewFields(m Model) map[string]any {
	usage := m.Usage
	if usageViewHasNativeIDs(usage) {
		usage = publicUsageView(usage)
	}
	fields := map[string]any{"usage": usage}
	if m.MachineHistory != nil || m.MachineHistoryData != nil || m.UsageState == UsageOff {
		fields["machine_history"] = machineHistoryFields(m)
	}
	return fields
}

// Cost JSON keeps its complete public source view. Retained native evidence
// selects the narrower public projection; new private carriers must join this
// check rather than enter the serialized source by default.
func usageViewHasNativeIDs(view *UsageView) bool {
	if view == nil {
		return false
	}
	if len(view.ModelStops) > 0 || len(view.ListedIDs) > 0 {
		return true
	}
	for _, account := range view.Accounts {
		if len(account.ListedIDs) > 0 {
			return true
		}
		for _, worker := range account.Workers {
			if len(worker.Sessions) > 0 {
				return true
			}
		}
	}
	return false
}

func decisionFields(m Model) map[string]any {
	rows := make([]viewDecision, 0, len(m.Decisions.Records))
	for _, row := range m.Decisions.Records {
		rows = append(rows, viewDecisionRecord(row))
	}
	return map[string]any{"decisions": map[string]any{"total": m.Decisions.Total, "records": rows}}
}

func requestSummary(v RequestView) map[string]any {
	groups := make([]map[string]any, 0)
	for _, group := range v.RecentGroups() {
		shown := group.ShownRequests()
		rows := make([]viewRequest, 0, len(shown))
		for _, r := range shown {
			m := r.Message
			rows = append(rows, viewRequest{ID: m.ID, Kind: m.Kind, Subject: m.Subject, From: m.From, To: m.To, Created: m.Created, ReplyBy: m.ReplyBy})
		}
		groups = append(groups, map[string]any{"addressee": group.Addressee, "total": len(group.Requests), "shown": rows})
	}
	return map[string]any{
		"recent": len(v.Recent), "older": len(v.Older), "undated": len(v.Undated),
		"coverage": v.Coverage, "recent_no_direct_reply": v.NoDirectReply,
		"recent_unknown_scope": v.UnknownScope, "groups": groups,
	}
}
