package board

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	OrderAudienceRoleKey    = "order_audience_role"
	OrderAudienceSessionKey = "order_audience_session"
	StandingOrderLabel      = "standing-order"
	WithdrawOrderLabel      = "standing-order-withdrawn"
	OrdersThread            = "standing-orders"
)

const orderAudienceMaxBytes = 128

func validOrderAudience(value string) bool {
	return value == "" || (len(value) <= orderAudienceMaxBytes && strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, format.IsControl) && !strings.ContainsFunc(value, format.IsBidiControl))
}

func normalizeOrderAudience(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > orderAudienceMaxBytes {
		return ""
	}
	return strings.Map(func(r rune) rune {
		if format.IsControl(r) || format.IsBidiControl(r) {
			return '�'
		}
		return r
	}, value)
}

type StandingOrder struct {
	Key             string `json:"key"`
	ID              string `json:"id"`
	Sender          string `json:"sender"`
	Created         string `json:"created"`
	Body            string `json:"body"`
	AudienceRole    string `json:"audience_role,omitempty"`
	AudienceSession string `json:"audience_session,omitempty"`
	Audience        string `json:"audience"`
}

func ownerDecision(m Message) bool {
	return m.From == reservedHuman && m.FromProject == "" && m.Kind == format.KindDecision
}

// StandingOrdersForSeat projects the owner's records for one coop seat.
// Entries must come from the owner's mailbox in the authenticated base root.
func StandingOrdersForSeat(entries []thread.Entry, session, role string) []StandingOrder {
	s := Snapshot{Messages: make(map[string]Message, len(entries))}
	for _, entry := range entries {
		key := "seat#" + entry.ID
		s.Messages[key] = Message{
			Key: key, Namespace: "seat", ID: entry.ID, From: entry.From, FromProject: entry.FromProject,
			Kind: entry.Kind, Created: entry.Created, Body: picture.RedactBody(entry.Body), Labels: entry.Labels,
			Refs: entry.Refs, Context: picture.PublicContext(entry.Context),
		}
	}
	orders := s.standingOrders()
	return slices.DeleteFunc(orders, func(order StandingOrder) bool {
		return order.AudienceSession != "" && order.AudienceSession != session ||
			order.AudienceRole != "" && order.AudienceRole != role
	})
}

// Resolve refs in the namespace of the owner's decision. Copies of a
// cross-session message share one key in the board snapshot.
func (s Snapshot) standingOrders() []StandingOrder {
	withdrawn := map[string]bool{}
	orders := []StandingOrder{}
	for key, m := range s.Messages {
		if !ownerDecision(m) {
			continue
		}
		switch {
		case slices.Contains(m.Labels, WithdrawOrderLabel):
			for _, ref := range m.Refs {
				withdrawn[m.Namespace+"#"+ref] = true
			}
		case slices.Contains(m.Labels, StandingOrderLabel):
			role, _ := m.Context[OrderAudienceRoleKey].(string)
			role = normalizeOrderAudience(role)
			session, _ := m.Context[OrderAudienceSessionKey].(string)
			session = normalizeOrderAudience(session)
			if role != "" {
				session = ""
			}
			audience := "All seats in this project"
			if role != "" {
				audience = "Role: " + role
			} else if session != "" {
				audience = "Session: " + session
			}
			orders = append(orders, StandingOrder{Key: key, ID: m.ID, Sender: m.From, Created: m.Created, Body: m.Body, AudienceRole: role, AudienceSession: session, Audience: audience})
		}
	}
	orders = slices.DeleteFunc(orders, func(o StandingOrder) bool { return withdrawn[o.Key] })
	slices.SortFunc(orders, func(a, b StandingOrder) int {
		at, _ := time.Parse(time.RFC3339Nano, a.Created)
		bt, _ := time.Parse(time.RFC3339Nano, b.Created)
		if n := bt.Compare(at); n != 0 {
			return n
		}
		return strings.Compare(b.Key, a.Key)
	})
	return orders
}

func (s Snapshot) fillOrders(m *Model) error {
	for i := range m.Orders {
		m.Orders[i].Body = s.verifiedMessage(m.Orders[i].Key).Body
	}
	return s.EvidenceError()
}

func writeOrders(b *strings.Builder, m Model) {
	b.WriteString("\n== Standing orders ==\n")
	if len(m.Orders) == 0 {
		b.WriteString("No active standing orders.\n")
	}
	for _, order := range m.Orders {
		fmt.Fprintf(b, "Audience: %s\n", order.Audience)
		body := strings.Map(func(r rune) rune {
			if r != '\n' && r != '\t' && (format.IsControl(r) || format.IsBidiControl(r)) {
				return '�'
			}
			return r
		}, order.Body)
		at, err := time.Parse(time.RFC3339Nano, order.Created)
		stamp := "Undated"
		if err == nil {
			stamp = at.Format(time.RFC3339Nano)
		}
		fmt.Fprintf(b, "%s  %s\n%s\n", stamp, order.Sender, body)
	}
}
