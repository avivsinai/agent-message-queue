package board

import (
	"fmt"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	OrderAudienceRoleKey    = boardcontract.OrderAudienceRoleKey
	OrderAudienceSessionKey = boardcontract.OrderAudienceSessionKey
	StandingOrderLabel      = boardcontract.StandingOrderLabel
	WithdrawOrderLabel      = boardcontract.WithdrawOrderLabel
	OrdersThread            = boardcontract.OrdersThread
)

func validOrderAudience(value string) bool { return boardcontract.ValidOrderAudience(value) }

func ownerDecision(m Message) bool {
	return m.From == reservedHuman && m.FromProject == "" && m.Kind == format.KindDecision
}

type StandingOrder = boardcontract.StandingOrder

// StandingOrdersForSeat projects the owner's records for one coop seat.
// Entries must come from the owner's mailbox in the authenticated base root.
func StandingOrdersForSeat(entries []thread.Entry, session, role string) []StandingOrder {
	return boardcontract.StandingOrdersForSeat(entries, session, role)
}

// Resolve refs in the namespace of the owner's decision. Copies of a
// cross-session message share one key in the board snapshot.
func (s Snapshot) standingOrders() []StandingOrder {
	messages := make([]boardcontract.OrderMessage, 0, len(s.Messages))
	for key, m := range s.Messages {
		messages = append(messages, boardcontract.OrderMessage{
			Key:         key,
			Namespace:   m.Namespace,
			ID:          m.ID,
			From:        m.From,
			FromProject: m.FromProject,
			Kind:        m.Kind,
			Created:     m.Created,
			Body:        m.Body,
			Labels:      m.Labels,
			Refs:        m.Refs,
			Context:     m.Context,
		})
	}
	return boardcontract.ProjectStandingOrders(messages)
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
				return '\uFFFD'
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
