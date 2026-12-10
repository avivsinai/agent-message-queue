package taskcost

// ComposeTaskCost combines independently attributed worker and lead costs.
// Lead cost enters only when its conversation was exclusive. Worker history
// being unavailable makes the total unavailable even if lead cost is known.
// Without lead exclusivity, only worker facts contribute and the result is a
// lower bound. Inputs are results from TaskCost over corresponding spans.
func ComposeTaskCost(worker, lead TaskCostResult, leadExclusive bool) TaskCostResult {
	result := TaskCostResult{
		Status:       StatusUnavailable,
		Reason:       worker.Reason,
		PricedRows:   worker.PricedRows,
		AcceptedRows: worker.AcceptedRows,
	}
	if leadExclusive {
		result.PricedRows += lead.PricedRows
		result.AcceptedRows += lead.AcceptedRows
	}
	if worker.Status == StatusUnavailable {
		return result
	}
	switch {
	case !leadExclusive:
		result.Status = StatusPartial
		result.Reason = ReasonWorkerOnly
	case worker.Status != StatusOK || lead.Status != StatusOK:
		result.Status = StatusPartial
		switch {
		case worker.Status == StatusPartial || lead.Status == StatusPartial:
			result.Reason = ReasonUnpricedRows
		default:
			result.Reason = lead.Reason
		}
	default:
		result.Status = StatusOK
		result.Reason = ""
	}
	var total float64
	hasAmount := false
	if worker.USD != nil {
		total += *worker.USD
		hasAmount = true
	}
	if leadExclusive && lead.USD != nil {
		total += *lead.USD
		hasAmount = true
	}
	if hasAmount {
		result.USD = &total
	}
	return result
}
