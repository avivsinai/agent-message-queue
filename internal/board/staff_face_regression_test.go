package board

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// A subscription estimate and metered charge on one seat must remain two
// facts. Staff PR #1924 review found the combined row and 75/25 shares.
func TestKindSeatsNeverShareMixedMoney(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var v UsageView
	for _, f := range []struct {
		kind  usage.AccountKind
		key   string
		money float64
	}{{usage.KindSubscription, "openai:sub", 80}, {usage.KindMetered, "openai:meter", 20}} {
		us := []Usage{{Window: usage.Window7d, Label: "last 7 d", Fresh: 30, CostUSD: &f.money}}
		model := ModelUsage{Model: "m", Harness: usage.Codex, Kind: f.kind, Usage: us}
		v.FleetByKind = append(v.FleetByKind, FleetKind{Kind: f.kind, Usage: us})
		v.Accounts = append(v.Accounts, AccountUsage{Key: f.key, Provider: "openai", Harness: usage.Codex, Kind: f.kind, Active: true, Workers: []WorkerUsage{{Session: "demo", Handle: "worker", Usage: us}}})
		v.FleetModelsByKind = append(v.FleetModelsByKind, model)
		v.Fleet = sumUsage(v.Fleet, us)
		v.SeatTurns = []SeatTurns{{Handle: "worker", Session: "demo", DoorbellTurns: 1, DoorbellCost: &f.money, DoorbellMedian: &f.money, OwnerCost: &f.money}}
	}
	p := buildCostPage(&v, now)
	if len(p.Seats) != 2 || !strings.Contains(p.Seats[0].Meta+" "+p.Seats[1].Meta, "openai:sub") || !strings.Contains(p.Seats[0].Meta+" "+p.Seats[1].Meta, "openai:meter") {
		t.Fatalf("mixed seat kinds were not separately attributed: %+v", p.Seats)
	}
	for _, seat := range p.Seats {
		if !strings.Contains(seat.Meta, kindPhrase(kindFromSeat(seat.Meta))) || !strings.Contains(seat.Cost, kindPhrase(kindFromSeat(seat.Meta))) {
			t.Errorf("billing label lost: %+v", seat)
		}
		if seat.Share == "75.0%" || seat.Share == "25.0%" || seat.Cost == "$100.00" {
			t.Errorf("mixed money/share: %+v", seat)
		}
	}
	if len(p.Turns) != 1 || p.Turns[0].Cost != "—" || p.Turns[0].Share != "" || p.Turns[0].Median != "—" || p.Turns[0].Turns != "1" {
		t.Errorf("mixed turn must withhold money, share and median: %+v", p.Turns)
	}
	if p.TurnsTotal == nil || !strings.Contains(p.TurnsTotal.Cost, "withheld") {
		t.Errorf("mixed turn total was silently summed: %+v", p.TurnsTotal)
	}
	var text strings.Builder
	writeUsage(&text, Model{Usage: &v, GeneratedAt: now})
	for _, want := range []string{"openai:sub", "openai:meter", "80.00", "20.00", "subscription estimate", "metered"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, text.String())
		}
	}
	if len(p.Models) != 2 || p.Models[0].Share != "all" || p.Models[1].Share != "all" || p.Models[0].Harness == p.Models[1].Harness {
		t.Errorf("model facts crossed kinds: %+v", p.Models)
	}
	if !strings.Contains(text.String(), "by trailing model") || !strings.Contains(text.String(), "subscription estimate") {
		t.Errorf("text omitted trailing model facts: %s", text.String())
	}
	var html bytes.Buffer
	if err := WriteHTML(&html, Model{Usage: &v, GeneratedAt: now}, "cost"); err != nil {
		t.Fatal(err)
	}
	for _, seat := range []string{"$80.00", "$20.00", "openai:sub", "openai:meter"} {
		if !strings.Contains(html.String(), seat) {
			t.Errorf("HTML lacks %q", seat)
		}
	}
}

func kindFromSeat(meta string) usage.AccountKind {
	if strings.Contains(meta, string(usage.KindMetered)) {
		return usage.KindMetered
	}
	return usage.KindSubscription
}

func TestQuotaHeadlineAndInactiveAllowance(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	capAccount := AccountUsage{Key: "openai:cap", Kind: usage.KindSubscription, Provider: "openai", Active: true, Limits: []usage.Limit{{Kind: "cap", Used: "95", Cap: "100", AsOf: now}, {Kind: "credits", Balance: "80", AsOf: now}}}
	if got := quotaHeadline([]AccountUsage{capAccount}, now); !strings.Contains(got, "allowance 5% left") || !strings.Contains(got, "80.0 credits") || strings.Contains(got, "run out") {
		t.Fatalf("allowance headline = %q", got)
	}
	pct20, pct4 := 20.0, 96.0
	at := func(p float64) usage.Limit {
		l := usage.Limit{Kind: "window", Name: "weekly", WindowMinutes: 10080, AsOf: now, UsedPercent: &p}
		reset := now.Add(24 * time.Hour)
		l.ResetsAt = &reset
		l.ProjectedRunout = projectedRunout(l)
		return l
	}
	inactive := AccountUsage{Key: "openai:old", Kind: usage.KindSubscription, Active: false, Limits: []usage.Limit{at(81.0)}}
	active := AccountUsage{Key: "openai:current", Kind: usage.KindSubscription, Active: true, Limits: []usage.Limit{at(pct4)}}
	v := &UsageView{Fleet: []Usage{{Window: usage.Window7d}}, Accounts: []AccountUsage{inactive, active}}
	if got := fleetCostHeadline(v, now); !strings.HasPrefix(got, "weekly quota 4% left.") {
		t.Errorf("wrong account won quota headline: %q", got)
	}
	healthy := []usage.Limit{at(pct20)}
	healthy[0].ProjectedRunout = nil
	active.Limits = healthy
	v.Accounts = []AccountUsage{active}
	if got := fleetCostHeadline(v, now); !strings.HasPrefix(got, "weekly quota 80% left.") {
		t.Errorf("healthy quota without runout was hidden: %q", got)
	}
	capAccount.Active = false
	problems := accountNearCap(Model{Usage: &UsageView{Accounts: []AccountUsage{capAccount}}}, now)
	if len(problems) != 1 || !strings.Contains(problems[0].Text, "95 of 100") {
		t.Errorf("inactive declared cap report = %+v", problems)
	}
	capAccount.Limits[0].Used = "50"
	if got := accountNearCap(Model{Usage: &UsageView{Accounts: []AccountUsage{capAccount}}}, now); len(got) != 0 {
		t.Errorf("inactive cap below threshold reported: %+v", got)
	}
}

func TestInternalTurnsRemainTokensAndRelayFallbackIsOnce(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	five, seven := 101., 202.
	us := []Usage{{Window: usage.Window5h, Label: "last 5 h", Fresh: 11, CacheRead: 5, Out: 9, Unpriced: 25, CostUSD: &five}, {Window: usage.Window7d, Label: "last 7 d", Fresh: 20, CacheRead: 10, Out: 8, Unpriced: 38, CostUSD: &seven}}
	a := AccountUsage{Key: "private@/demo", Kind: usage.KindInternal, Provider: "private", Harness: usage.Pi, Active: true, Workers: []WorkerUsage{{Session: "demo", Handle: "worker", Usage: us}}, Other: us, OtherSessions: 1, Models: []ModelUsage{{Model: "private", Harness: usage.Pi, Usage: us}}}
	v := &UsageView{Fleet: us, FleetByKind: []FleetKind{{Kind: usage.KindInternal, Usage: us}}, FleetModelsByKind: []ModelUsage{{Model: "private", Harness: usage.Pi, Kind: usage.KindInternal, Usage: us}}, Accounts: []AccountUsage{a}, SeatTurns: []SeatTurns{{Handle: "worker", Session: "demo", DoorbellTurns: 1, DoorbellCost: &five, OwnerCost: &seven}}}
	p := buildCostPage(v, now)
	contents := []string{p.Headline, fmt.Sprint(p.Notes), fmt.Sprint(p.Seats), fmt.Sprint(p.Models), fmt.Sprint(p.Turns), fmt.Sprint(p.Limits)}
	for _, content := range contents {
		for _, bad := range []string{"$101.00", "$202.00", "no price", "unpriced"} {
			if strings.Contains(content, bad) {
				t.Errorf("internal face emits price warning/money %q in %q", bad, content)
			}
		}
	}
	if !strings.Contains(fmt.Sprint(p.Turns), "last 5 h: 11 fresh, 5 cached, 9 output tokens") || p.Turns[0].Turns != "1" || p.Turns[0].Share != "" {
		t.Errorf("internal turns lack token counts or carry share: %+v", p.Turns)
	}
	if !strings.Contains(fmt.Sprint(p.Models), "last 7 d: 20 fresh, 10 cached, 8 output tokens") {
		t.Errorf("internal model lacks tokens: %+v", p.Models)
	}
	var html bytes.Buffer
	if err := WriteHTML(&html, Model{Usage: v, GeneratedAt: now}, "cost"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html.String(), "unpriced") || strings.Contains(html.String(), "$101.00") {
		t.Errorf("serialized internal page has price warning: %s", html.String())
	}
	relay := AccountUsage{Key: "anthropic:relay", Kind: usage.KindSubscription, Harness: usage.Claude, Limits: []usage.Limit{{Kind: "unknown", Reason: "limit unknown (status line relay off)"}}}
	page := buildCostPage(&UsageView{Fleet: us, Accounts: []AccountUsage{relay}}, now)
	var text strings.Builder
	writeUsage(&text, Model{Usage: &UsageView{Fleet: us, Accounts: []AccountUsage{relay}}, GeneratedAt: now})
	for _, got := range []string{fmt.Sprint(page.Limits), text.String()} {
		if n := strings.Count(got, "No pre-limit quota reading"); n != 1 {
			t.Errorf("relay disclosure = %d in %s", n, got)
		}
	}
}

func TestTypedProjectionRetainsTrailingKindModels(t *testing.T) {
	m, now := liveBoardUsage(t)
	m.Usage.Accounts[0].Kind = usage.KindSubscription
	m.Usage.FleetByKind = []FleetKind{{Kind: usage.KindSubscription, Usage: m.Usage.Fleet}}
	// The production projection is rebuilt by a second typed case below;
	// the stored typed view must render FleetModels, never aligned 7d=10.
	if got, _ := windowOf(m.Usage.FleetModels[0].Usage, usage.Window7d); got.Out != 1010 {
		t.Fatalf("published trailing model = %d output", got.Out)
	}
	page := buildCostPage(m.Usage, now)
	if len(page.Models) != 1 || page.Models[0].Output != "1.0K" {
		t.Fatalf("rendered trailing model = %+v", page.Models)
	}
	_, report := twoModelUsageReport(t)
	for i := range report.Accounts {
		report.Accounts[i].Kind = usage.KindSubscription
		if i%2 == 1 {
			report.Accounts[i].Kind = usage.KindMetered
		}
	}
	projection := WithUsage(Model{GeneratedAt: now}, report, nil).Usage
	byKind := map[usage.AccountKind]map[string]ModelUsage{}
	for _, model := range projection.FleetModelsByKind {
		if byKind[model.Kind] == nil {
			byKind[model.Kind] = map[string]ModelUsage{}
		}
		byKind[model.Kind][model.Model] = model
	}
	for _, model := range projection.FleetModels {
		for kind, models := range byKind {
			got, ok := models[model.Model]
			if !ok {
				t.Errorf("kind %q lacks trailing model %q", kind, model.Model)
				continue
			}
			w, ww := got.Usage[1], model.Usage[1]
			if w.CostUSD != nil && ww.CostUSD != nil && *w.CostUSD == *ww.CostUSD {
				v := *w.CostUSD
				w.CostUSD = &v
				ww.CostUSD = &v
			}
			if w != ww {
				t.Errorf("kind %q trailing model %q differs from published window: %+v != %+v", kind, model.Model, w, ww)
			}
		}
	}
}
