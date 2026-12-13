package taskcost

// ComposeTaskCost combines independently attributed worker and lead costs.
// Without worker exclusivity the result is unavailable/not_exclusive, with no
// money or response coverage. Lead cost and coverage enter only
// when the lead was exclusive. Worker unavailability makes the total
// unavailable regardless of lead cost and excludes lead coverage.
// Without lead exclusivity, only worker facts contribute and the result is a
// lower bound. Inputs are results from TaskCost over corresponding spans.
func ComposeTaskCost(worker, lead TaskCostResult, workerExclusive, leadExclusive bool) TaskCostResult {
	result := TaskCostResult{
		Status:       StatusUnavailable,
		Reason:       worker.Reason,
		CostKind:     worker.CostKind,
		PricedRows:   worker.PricedRows,
		AcceptedRows: worker.AcceptedRows,
	}
	if !workerExclusive {
		result.Reason = ReasonNotExclusive
		result.PricedRows = 0
		result.AcceptedRows = 0
		return result
	}
	if worker.Status == StatusUnavailable {
		return result
	}
	if leadExclusive {
		result.PricedRows += lead.PricedRows
		result.AcceptedRows += lead.AcceptedRows
		result.CostKind = mergeCostKind(result.CostKind, lead.CostKind)
	}
	switch {
	case !leadExclusive:
		result.Status = StatusPartial
		result.Reason = ReasonWorkerOnly
	case worker.Status != StatusOK || lead.Status != StatusOK:
		result.Status = StatusPartial
		switch {
		case worker.Status == StatusOK && lead.AcceptedRows == 0 && lead.Reason == ReasonNoRows:
			// No lead responses in this working interval is idle work, not an
			// unpriced response. Do not contradict a complete worker price.
			result.Status, result.Reason = StatusOK, ""
		case worker.Status == StatusPartial || lead.Status == StatusPartial || lead.AcceptedRows > 0:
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
