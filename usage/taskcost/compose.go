package taskcost

// ComposeTaskCost combines independently attributed worker and lead costs,
// tokens, and duration. Without worker exclusivity the result is
// unavailable/not_exclusive, with no money, tokens, duration, or coverage.
// Lead facts enter only when the lead was exclusive. Worker USD
// unavailability keeps USD unavailable regardless of lead cost; token counts
// compose independently so unpriced worker rows still retain attributed
// tokens. Without lead exclusivity, only worker facts contribute and the
// result is a lower bound. Inputs are results from TaskCost over corresponding
// spans.
func ComposeTaskCost(worker, lead TaskCostResult, workerExclusive, leadExclusive bool) TaskCostResult {
	result := TaskCostResult{
		Status:          StatusUnavailable,
		Reason:          worker.Reason,
		CostKind:        worker.CostKind,
		PricedRows:      worker.PricedRows,
		AcceptedRows:    worker.AcceptedRows,
		TokenStatus:     TokenStatusUnavailable,
		DurationSeconds: worker.DurationSeconds,
		InFlight:        worker.InFlight,
	}
	if !workerExclusive {
		result.Reason = ReasonNotExclusive
		result.PricedRows = 0
		result.AcceptedRows = 0
		result.DurationSeconds = 0
		return result
	}
	if leadExclusive && lead.InFlight {
		result.InFlight = true
	}

	wTokStatus := normalizedTokenStatus(worker)
	lTokStatus := normalizedTokenStatus(lead)
	if worker.Tokens != nil && wTokStatus != TokenStatusUnavailable {
		tok := *worker.Tokens
		tokenRows := worker.TokenRows
		var tokenStatus string
		switch {
		case !leadExclusive:
			tokenStatus = TokenStatusPartial
		case lead.Tokens != nil && lTokStatus != TokenStatusUnavailable:
			tok = AddTokenUsage(tok, *lead.Tokens)
			tokenRows += lead.TokenRows
			if wTokStatus == TokenStatusOK && lTokStatus == TokenStatusOK {
				tokenStatus = TokenStatusOK
			} else {
				tokenStatus = TokenStatusPartial
			}
		case lead.AcceptedRows == 0 && (lead.Reason == ReasonNoRows || (lead.Reason == "" && lead.Status == StatusOK)):
			// Idle or self-led span carries no missing lead token coverage.
			tokenStatus = wTokStatus
		default:
			tokenStatus = TokenStatusPartial
		}
		result.Tokens = &tok
		result.TokenRows = tokenRows
		result.TokenStatus = tokenStatus
	}

	if worker.Status == StatusUnavailable {
		if result.InFlight && result.TokenStatus == TokenStatusOK {
			result.TokenStatus = TokenStatusPartial
		}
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
			if worker.Reason == ReasonInFlight || lead.Reason == ReasonInFlight {
				if worker.Reason == ReasonUnpricedRows || lead.Reason == ReasonUnpricedRows ||
					(worker.AcceptedRows > worker.PricedRows) || (lead.AcceptedRows > lead.PricedRows) {
					result.Reason = ReasonUnpricedRows
				} else {
					result.Reason = ReasonInFlight
				}
			} else {
				result.Reason = ReasonUnpricedRows
			}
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
	if result.InFlight {
		result = MarkInFlight(result)
	}
	return result
}
