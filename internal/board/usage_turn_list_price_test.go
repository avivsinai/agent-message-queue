package board

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Review of this change: recorded turn fields changed meaning, and public
// figures used native unpriced counts and totals for their shares.
func TestRecordedCostFacesKeepNativeTurnsAndUsePublicCoverage(t *testing.T) {
	one, two, table, nativeTotal, tableTotal := 1.0, 2.0, 100.0, 3.0, 200.0
	key := usage.RosterKey{Session: "demo", Handle: "worker"}
	turns := map[usage.RosterKey]*usage.Turns{key: {
		Doorbell: usage.TurnClass{Turns: 1, Counts: usage.Counts{
			In: 2_000_000, Cost: &one, CostKind: "catalog estimate", ListPrice: &table,
			ListPriceKind: usage.ListPrice, ListPriceUnpriced: 1_000_000,
		}},
		Owner: usage.TurnClass{Turns: 1, Counts: usage.Counts{
			In: 1_000_000, Cost: &two, CostKind: "catalog estimate",
			ListPrice: &table, ListPriceKind: usage.ListPrice,
		}},
		DoorbellTurns: []usage.Turn{{Counts: usage.Counts{
			Cost: &one, CostKind: "catalog estimate", ListPrice: &table, ListPriceKind: usage.ListPrice,
		}}},
	}}
	got := seatTurnsView(turns, nil, nil)
	if len(got) != 1 {
		t.Fatalf("turn rows = %d, want 1", len(got))
	}
	st := got[0]
	if st.DoorbellCost == nil || *st.DoorbellCost != one || st.OwnerCost == nil || *st.OwnerCost != two || st.DoorbellMedian == nil || *st.DoorbellMedian != one {
		t.Errorf("native turn fields changed meaning: %+v", st)
	}
	encoded, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["doorbell_cost"] != one || wire["owner_cost"] != two || wire["doorbell_median_cost"] != one ||
		wire["doorbell_list_price_cost"] != table || wire["owner_list_price_cost"] != table || wire["doorbell_list_price_median_cost"] != table {
		t.Errorf("turn JSON must keep native fields and add public fields: %s", encoded)
	}

	fresh := Usage{Window: usage.Window7d, Label: "last 7 d", Fresh: 3_000_000}
	fresh.CostUSD, fresh.CostKind = &nativeTotal, "catalog estimate"
	fresh.ListPriceUSD, fresh.ListPriceKind = &tableTotal, usage.ListPrice
	fresh.ListPriceUnpriced = 1_000_000
	five := fresh
	five.Window, five.Label = usage.Window5h, "last 5 h"
	rows := []Usage{five, fresh}
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		kind usage.AccountKind
	}{{"legacy", usage.KindUnknown}, {"typed estimate", usage.KindSubscription}} {
		t.Run(tc.name, func(t *testing.T) {
			view := &UsageView{
				Accounts: []AccountUsage{{Kind: tc.kind, Workers: []WorkerUsage{{Session: "demo", Handle: "worker", Usage: rows}}}},
				Fleet:    rows, SeatTurns: got,
			}
			if tc.kind != "" {
				view.FleetByKind = []FleetKind{{Kind: tc.kind, Usage: rows}}
			}
			page := buildCostPage(view, now)
			// The tokens that make the headline a lower bound are in the
			// lines that stay in view, not in the folded ones.
			face := fmt.Sprint(page.Headline, page.Kinds, page.Notes)
			if !strings.Contains(face, "$200.00") || !strings.Contains(face, "1.0M tokens") {
				t.Errorf("public fleet coverage lost table-unpriced tokens: %q; %v", page.Headline, page.Notes)
			}
			if len(page.Turns) != 1 || page.Turns[0].Share != "" || !page.Turns[0].OrMore {
				t.Errorf("turn share/bound mixed public and native facts: %+v", page.Turns)
			}
			// Review of the Usage page: this bound comes from tokens with no
			// price. The page said that a file was not read, which is false here.
			turns := viewHTML(t, renderClarityPage(t, Model{GeneratedAt: now, Usage: view}), `<section class="usage-turns"`)
			if !strings.Contains(turns, `<span class="cell-sub">or more</span>`) || strings.Contains(turns, "files not read") {
				t.Errorf("the alert-turn bound names a cause that it does not have:\n%s", turns)
			}
			// Review of the Usage page of a partial read: the line under this
			// table said that "or more" counts only the files read. The status
			// face keeps that sentence; the page names the causes of this table.
			partial := *view
			partial.Fleet = []Usage{five, fresh}
			partial.Fleet[1].Partial = true
			turns = viewHTML(t, renderClarityPage(t, Model{GeneratedAt: now, Usage: &partial}), `<section class="usage-turns"`)
			if strings.Contains(turns, "count only the files") || !strings.Contains(turns, "In this table, \u201cor more\u201d means that the cost does not count tokens with no price, a session that was not measured, or prompts over the session limit.") {
				t.Errorf("the line under the alert-turn table does not say what its bound means:\n%s", turns)
			}
			if note := statusForModel(Model{GeneratedAt: now, Usage: &partial}).TurnsNote; !strings.HasSuffix(note, "Figures marked \u201cor more\u201d count only the files this snapshot read.") || strings.Contains(note, "In this table") {
				t.Errorf("the status face changed its turn coverage note: %q", note)
			}
			var text strings.Builder
			writeUsage(&text, Model{GeneratedAt: now, Usage: view})
			bound := "at least $100.00"
			if tc.kind != usage.KindUnknown {
				bound = "(lower bound)"
			}
			if !strings.Contains(text.String(), "1.0M") || !strings.Contains(text.String(), bound) {
				t.Errorf("text lost public coverage or denominator:\n%s", text.String())
			}
			if tc.kind == usage.KindUnknown {
				complete := *view
				complete.Fleet = append([]Usage(nil), complete.Fleet...)
				complete.Accounts[0].Workers[0].Usage = append([]Usage(nil), complete.Accounts[0].Workers[0].Usage...)
				for i := range complete.Fleet {
					complete.Fleet[i].ListPriceUnpriced = 0
				}
				for i := range complete.Accounts[0].Workers[0].Usage {
					complete.Accounts[0].Workers[0].Usage[i].ListPriceUnpriced = 0
				}
				complete.SeatTurns = append([]SeatTurns(nil), complete.SeatTurns...)
				for i := range complete.SeatTurns {
					complete.SeatTurns[i].DoorbellListPriceUnpriced = 0
					complete.SeatTurns[i].OwnerListPriceUnpriced = 0
				}
				completePage := buildCostPage(&complete, now)
				if len(completePage.Turns) != 1 || completePage.Turns[0].Share != "50.0%" || completePage.Turns[0].OrMore {
					t.Errorf("fully priced turn did not use its public total: %+v", completePage.Turns)
				}
				var completeText strings.Builder
				writeUsage(&completeText, Model{GeneratedAt: now, Usage: &complete})
				if !strings.Contains(completeText.String(), "50.0% of fleet") {
					t.Errorf("fully priced text did not use its public total:\n%s", completeText.String())
				}
			}
		})
	}

	metered := &UsageView{
		Accounts:    []AccountUsage{{Kind: usage.KindMetered, Workers: []WorkerUsage{{Session: "demo", Handle: "worker", Usage: rows}}}},
		Fleet:       rows,
		FleetByKind: []FleetKind{{Kind: usage.KindMetered, Usage: rows}},
		SeatTurns:   got,
	}
	meteredPage := buildCostPage(metered, now.UTC())
	if !strings.Contains(fmt.Sprint(meteredPage.Headline, meteredPage.Kinds), "$3.00") || strings.Contains(fmt.Sprint(meteredPage.Headline, meteredPage.Kinds), "$200.00") || len(meteredPage.Turns) != 1 || meteredPage.Turns[0].Cost != "$1.00" || meteredPage.Turns[0].Share != "33.3%" || meteredPage.Turns[0].OrMore || meteredPage.Turns[0].Owner != "1 · $2.00" {
		t.Errorf("metered totals switched to public money or coverage: %q; %+v", meteredPage.Headline, meteredPage.Turns)
	}
	var meteredText strings.Builder
	writeUsage(&meteredText, Model{GeneratedAt: now.UTC(), Usage: metered})
	if !strings.Contains(meteredText.String(), "metered $1.00") || strings.Contains(meteredText.String(), "$100.00") {
		t.Errorf("metered text switched to public figures:\n%s", meteredText.String())
	}
}
