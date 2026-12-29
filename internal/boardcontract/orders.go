// Package boardcontract defines thin, non-UI data contracts and pure helpers
// shared between amq (internal/cli, internal/dispatch) and amq-board
// (internal/board, cmd/amq-board) so cmd/amq never links the fleet board or
// its embedded web UI.
package boardcontract

import (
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

// OwnerAuditDeclinedLabel marks the owner's refusal of a review audit question.
const OwnerAuditDeclinedLabel = "owner-audit-declined"

const orderAudienceMaxBytes = 128

// ValidOrderAudience reports whether value is an accepted standing-order
// audience tag.
func ValidOrderAudience(value string) bool {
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
			return '\uFFFD'
		}
		return r
	}, value)
}

// StandingOrder is one active owner decision projected for a project, role, or
// session audience.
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

// OrderMessage is the minimal message shape needed to project standing orders.
type OrderMessage struct {
	Key         string
	Namespace   string
	ID          string
	From        string
	FromProject string
	Kind        string
	Created     string
	Body        string
	Labels      []string
	Refs        []string
	Context     map[string]any
}

// ProjectStandingOrders resolves active standing orders from owner decisions,
// honoring withdrawals in each decision's namespace.
func ProjectStandingOrders(messages []OrderMessage) []StandingOrder {
	withdrawn := map[string]bool{}
	orders := []StandingOrder{}
	for _, m := range messages {
		if m.From != thread.HumanHandle || m.FromProject != "" || m.Kind != format.KindDecision {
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
			orders = append(orders, StandingOrder{
				Key:             m.Key,
				ID:              m.ID,
				Sender:          m.From,
				Created:         m.Created,
				Body:            m.Body,
				AudienceRole:    role,
				AudienceSession: session,
				Audience:        audience,
			})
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

// StandingOrdersForSeat projects the owner's records for one coop seat.
// Entries must come from the owner's mailbox in the authenticated base root.
func StandingOrdersForSeat(entries []thread.Entry, session, role string) []StandingOrder {
	messages := make([]OrderMessage, 0, len(entries))
	for _, entry := range entries {
		key := "seat#" + entry.ID
		messages = append(messages, OrderMessage{
			Key:         key,
			Namespace:   "seat",
			ID:          entry.ID,
			From:        entry.From,
			FromProject: entry.FromProject,
			Kind:        entry.Kind,
			Created:     entry.Created,
			Body:        picture.RedactBody(entry.Body),
			Labels:      entry.Labels,
			Refs:        entry.Refs,
			Context:     picture.PublicContext(entry.Context),
		})
	}
	orders := ProjectStandingOrders(messages)
	return slices.DeleteFunc(orders, func(order StandingOrder) bool {
		return order.AudienceSession != "" && order.AudienceSession != session ||
			order.AudienceRole != "" && order.AudienceRole != role
	})
}
