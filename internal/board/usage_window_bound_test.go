package board

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestTurnTruncationIsPublicAndVisible(t *testing.T) {
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	turns := &usage.Turns{From: at, Truncated: 3}
	turns.Owner.Turns = 2
	price := 1.5
	turns.Doorbell.Turns = 1
	turns.DoorbellTurns = []usage.Turn{{Counts: usage.Counts{Cost: &price, ListPrice: &price}}}
	st := seatTurnsView(map[usage.RosterKey]*usage.Turns{{Session: "session1", Handle: "worker"}: turns}, nil, nil)[0]
	view := &UsageView{
		Fleet: []Usage{{Window: "7d"}}, SeatTurns: []SeatTurns{st},
	}
	got := publicUsageView(testLabelKey, view)
	if got.SeatTurns[0].TruncatedPrompts != 3 {
		t.Fatalf("public usage = %+v, want truncation", got)
	}
	encoded, err := json.Marshal(got.SeatTurns[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"doorbell_median_cost"`) || strings.Contains(string(encoded), `"doorbell_list_price_median_cost"`) {
		t.Fatalf("truncated public row exposes precise median: %s", encoded)
	}
	complete := *turns
	complete.Truncated = 0
	completeRow := seatTurnsView(map[usage.RosterKey]*usage.Turns{{Session: "session1", Handle: "worker"}: &complete}, nil, nil)[0]
	if completeRow.DoorbellMedian == nil || completeRow.DoorbellListPriceMedian == nil {
		t.Fatalf("complete row lost medians: %+v", completeRow)
	}
	view.Accounts = []AccountUsage{{Kind: usage.KindSubscription, Workers: []WorkerUsage{{Session: "session1", Handle: "worker"}}}}
	figures, _ := turnFigures(view)
	if !figures[usage.KindSubscription].partial {
		t.Fatal("truncated turn cost was not marked partial")
	}
	page := &pageCost{}
	buildTurnsTable(page, view, pageHarnessLabel)
	if !strings.Contains(page.TurnsNote, "3 prompts over the 10000-prompt session cap") || !strings.Contains(page.TurnsNote, "shares and medians are omitted") {
		t.Fatalf("turns note = %q, want named cap and imprecise figures", page.TurnsNote)
	}
	if len(page.Turns) != 1 || page.Turns[0].Share != "" || page.Turns[0].Median != "" {
		t.Fatalf("turn row = %+v, want no precise share or median", page.Turns)
	}
}

func TestMergeTurnsPreservesMeasuredFromWithTruncatedSession(t *testing.T) {
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	measured := &usage.Turns{From: at}
	truncated := &usage.Turns{Truncated: 1}
	for _, order := range []struct {
		name string
		into *usage.Turns
		from *usage.Turns
	}{{"measured first", &usage.Turns{From: at}, truncated}, {"truncated first", &usage.Turns{Truncated: 1}, measured}} {
		t.Run(order.name, func(t *testing.T) {
			mergeTurns(order.into, order.from)
			if !order.into.From.Equal(at) || order.into.Truncated != 1 {
				t.Fatalf("merged From = %v, truncated = %d; want %v, 1", order.into.From, order.into.Truncated, at)
			}
		})
	}
}
