package taskcost

import "testing"

func TestComposeTaskCostEveryStatusCombination(t *testing.T) {
	workerOK := priced(1.5, 2, 2)
	workerPartial := partial(money(0.75), 1, 2)
	leadOK := priced(2.5, 3, 3)
	leadPartial := partial(money(1.25), 1, 3)
	tests := []struct {
		name           string
		worker, lead   TaskCostResult
		leadExclusive  bool
		status, reason string
		usd            *float64
		priced, rows   int
	}{
		{"ok/ok includes both", workerOK, leadOK, true, StatusOK, "", money(4), 5, 5},
		{"ok/partial includes both lower bounds", workerOK, leadPartial, true, StatusPartial, ReasonUnpricedRows, money(2.75), 3, 5},
		{"ok/unavailable retains partial worker cost", workerOK, unavailable(), true, StatusPartial, ReasonNoRows, money(1.5), 2, 2},
		{"partial/ok includes both", workerPartial, leadOK, true, StatusPartial, ReasonUnpricedRows, money(3.25), 4, 5},
		{"partial/partial includes both lower bounds", workerPartial, leadPartial, true, StatusPartial, ReasonUnpricedRows, money(2), 2, 5},
		{"partial/unavailable keeps missing prices visible", workerPartial, unavailable(), true, StatusPartial, ReasonUnpricedRows, money(0.75), 1, 2},
		{"unavailable/ok cannot use lead alone", unavailable(), leadOK, true, StatusUnavailable, ReasonNoRows, nil, 0, 0},
		{"unavailable/partial remains unavailable", unavailable(), leadPartial, true, StatusUnavailable, ReasonNoRows, nil, 0, 0},
		{"unavailable/unavailable has no amount", unavailable(), unavailable(), true, StatusUnavailable, ReasonNoRows, nil, 0, 0},
		{"ok/ok shared lead is worker only", workerOK, leadOK, false, StatusPartial, ReasonWorkerOnly, money(1.5), 2, 2},
		{"ok/partial shared lead is worker only", workerOK, leadPartial, false, StatusPartial, ReasonWorkerOnly, money(1.5), 2, 2},
		{"ok/unavailable shared lead is worker only", workerOK, unavailable(), false, StatusPartial, ReasonWorkerOnly, money(1.5), 2, 2},
		{"partial/ok shared lead is worker only", workerPartial, leadOK, false, StatusPartial, ReasonWorkerOnly, money(0.75), 1, 2},
		{"partial/partial shared lead is worker only", workerPartial, leadPartial, false, StatusPartial, ReasonWorkerOnly, money(0.75), 1, 2},
		{"partial/unavailable shared lead is worker only", workerPartial, unavailable(), false, StatusPartial, ReasonWorkerOnly, money(0.75), 1, 2},
		{"unavailable/ok shared lead remains unavailable", unavailable(), leadOK, false, StatusUnavailable, ReasonNoRows, nil, 0, 0},
		{"unavailable/partial shared lead remains unavailable", unavailable(), leadPartial, false, StatusUnavailable, ReasonNoRows, nil, 0, 0},
		{"unavailable/unavailable shared lead remains unavailable", unavailable(), unavailable(), false, StatusUnavailable, ReasonNoRows, nil, 0, 0},
	}
	for _, tt := range tests {
		for _, workerExclusive := range []bool{true, false} {
			name, wantStatus, wantReason := tt.name, tt.status, tt.reason
			wantUSD, wantPriced, wantAccepted := tt.usd, tt.priced, tt.rows
			if !workerExclusive {
				name += " without worker exclusivity"
				wantStatus, wantReason, wantUSD = StatusUnavailable, ReasonNotExclusive, nil
				wantPriced, wantAccepted = tt.worker.PricedRows, tt.worker.AcceptedRows
			}
			t.Run(name, func(t *testing.T) {
				got := ComposeTaskCost(tt.worker, tt.lead, workerExclusive, tt.leadExclusive)
				if got.Status != wantStatus || got.Reason != wantReason || got.PricedRows != wantPriced || got.AcceptedRows != wantAccepted {
					t.Fatalf("ComposeTaskCost = %+v, want status=%s reason=%q priced=%d accepted=%d", got, wantStatus, wantReason, wantPriced, wantAccepted)
				}
				if wantUSD == nil {
					if got.USD != nil {
						t.Fatalf("ComposeTaskCost USD = %v, want unknown", *got.USD)
					}
				} else if got.USD == nil || *got.USD != *wantUSD {
					t.Fatalf("ComposeTaskCost USD = %#v, want %v", got.USD, *wantUSD)
				}
			})
		}
	}
}

func TestComposeTaskCostWithNoPricedWorkerRowsIsUnavailable(t *testing.T) {
	worker := TaskCostResult{Status: StatusUnavailable, Reason: ReasonUnpricedRows, AcceptedRows: 2}
	got := ComposeTaskCost(worker, priced(2.5, 1, 1), true, true)
	if got.Status != StatusUnavailable || got.Reason != ReasonUnpricedRows || got.USD != nil || got.PricedRows != 0 || got.AcceptedRows != 2 {
		t.Fatalf("ComposeTaskCost = %+v, want unavailable worker cost and retained row coverage", got)
	}
}

func TestComposeTaskCostPreservesKnownZero(t *testing.T) {
	zero := priced(0, 1, 1)
	got := ComposeTaskCost(zero, zero, true, true)
	if got.Status != StatusOK || got.USD == nil || *got.USD != 0 || got.PricedRows != 2 || got.AcceptedRows != 2 {
		t.Fatalf("ComposeTaskCost = %+v, want known zero dollars", got)
	}
}

func money(value float64) *float64 { return &value }

func priced(amount float64, pricedRows, accepted int) TaskCostResult {
	return TaskCostResult{Status: StatusOK, USD: money(amount), PricedRows: pricedRows, AcceptedRows: accepted}
}

func partial(amount *float64, pricedRows, accepted int) TaskCostResult {
	return TaskCostResult{Status: StatusPartial, USD: amount, Reason: ReasonUnpricedRows, PricedRows: pricedRows, AcceptedRows: accepted}
}

func unavailable() TaskCostResult {
	return TaskCostResult{Status: StatusUnavailable, Reason: ReasonNoRows}
}
