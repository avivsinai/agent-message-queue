package dispatch

import (
	"time"

	"github.com/avivsinai/agent-message-queue/internal/budget"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const budgetID = "budget_reservation"

func (o *operation) reserve() error {
	id, err := budget.Reserve(o.BudgetRoot, o.To, o.ForceBudget != "", func() map[string]time.Time {
		closed := map[string]time.Time{}
		for _, ob := range thread.ReduceObligations([]thread.ScanRoot{o.Root}, o.h.entries, time.Time{}, nil).Obligations {
			if ob.Closed && ob.ClosedBy != nil && ob.Opener.Kind == format.KindTodo && ob.Opener.ContextError == "" {
				if id, ok := ob.Opener.Context[budgetID].(string); ok && !ob.ClosedBy.RawTime.Before(ob.Opener.RawTime) {
					closed[id] = ob.ClosedBy.RawTime
				}
			}
		}
		return closed
	})
	if err != nil {
		return exitcode.ActionRequiredError("dispatch budget: %v", err)
	}
	o.reservation = id
	return nil
}
