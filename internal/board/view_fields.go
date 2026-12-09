package board

import "time"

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
