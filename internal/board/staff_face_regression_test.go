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
		v.FleetByKind = append(v.FleetByKind, FleetKind{Kind: f.kind, Usage: us})
		v.Accounts = append(v.Accounts, AccountUsage{Key: f.key, Provider: "openai", Harness: usage.Codex, Kind: f.kind, Active: true, Workers: []WorkerUsage{{Session: "demo", Handle: "worker", Usage: us}}})
		v.FleetModels = append(v.FleetModels, ModelUsage{Model: "m", Harness: usage.Codex, Usage: us})
		v.Fleet = sumUsage(v.Fleet, us)
		v.SeatTurns = []SeatTurns{{Handle: "worker", Session: "demo", DoorbellTurns: 1, DoorbellCost: &f.money, DoorbellMedian: &f.money, OwnerCost: &f.money}}
	}
	p := buildCostPage(&v, now)
	// Each seat names its account by display name, never by its raw key.
	if len(p.Seats) != 2 || !strings.Contains(p.Seats[0].Meta+" "+p.Seats[1].Meta, "OpenAI #sub") || !strings.Contains(p.Seats[0].Meta+" "+p.Seats[1].Meta, "OpenAI #meter") {
		t.Fatalf("mixed seat kinds were not separately attributed: %+v", p.Seats)
	}
	for _, seat := range p.Seats {
		// The line under the agent names the billing kind; the cost cell is
		// the one figure.
		if kind := kindPhrase(kindFromSeat(seat.Meta)); !strings.Contains(seat.Meta, kind) || seat.Cost != "$80.00" && seat.Cost != "$20.00" {
			t.Errorf("billing label lost, or the cost cell is not one figure: %+v", seat)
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
	if len(p.Models) != 2 || p.Models[0].Share != "" || p.Models[1].Share != "" || p.Models[0].Cost != "cost by kind unavailable" || p.Models[0].Fresh != "30" {
		t.Errorf("model facts crossed kinds: %+v", p.Models)
	}
	if !strings.Contains(text.String(), "by trailing model") || !strings.Contains(text.String(), "subscription estimate") {
		t.Errorf("text omitted trailing model facts: %s", text.String())
	}
	var html bytes.Buffer
	if err := WriteHTML(&html, withTestLabelKeyModel(Model{Usage: &v, GeneratedAt: now}), "cost"); err != nil {
		t.Fatal(err)
	}
	// Review of the Usage page: one alert turn whose money is withheld had an
	// empty cost cell. It says "no price".
	for _, seat := range []string{"$80.00", "$20.00", "OpenAI #sub", "OpenAI #meter", `data-label="Their cost">no price</td>`} {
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
	if got := quotaHeadline([]AccountUsage{capAccount}, now); !strings.Contains(got, "openai #cap · spend cap · 5% left") || !strings.Contains(got, "openai #cap · 80 credits") || strings.Contains(got, "not reported") || strings.Contains(got, "run out") {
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
	if got := fleetCostHeadline(v, now); !strings.HasPrefix(got, "openai #current · weekly quota · 4% left, resets ") {
		t.Errorf("wrong account won quota headline: %q", got)
	}
	healthy := []usage.Limit{at(pct20)}
	healthy[0].ProjectedRunout = nil
	active.Limits = healthy
	v.Accounts = []AccountUsage{active}
	if got := fleetCostHeadline(v, now); !strings.HasPrefix(got, "openai #current · weekly quota · 80% left, resets ") {
		t.Errorf("healthy quota without runout was hidden: %q", got)
	}
	capAccount.Active = false
	problems := accountNearCap(withTestLabelKeyModel(Model{Usage: &UsageView{Accounts: []AccountUsage{capAccount}}}), now)
	if len(problems) != 0 {
		t.Errorf("inactive cap must not alert = %+v", problems)
	}
	// lf55: the previous login can lack a known billing kind.
	capAccount.Kind, capAccount.RemoteKey = usage.KindUnknown, "old-login"
	if got := accountNearCap(withTestLabelKeyModel(Model{Usage: &UsageView{Accounts: []AccountUsage{capAccount}}}), now); len(got) != 0 {
		t.Errorf("retained inactive login raised a cap alert: %+v", got)
	}
	capAccount.Limits[0].Used = "50"
	if got := accountNearCap(withTestLabelKeyModel(Model{Usage: &UsageView{Accounts: []AccountUsage{capAccount}}}), now); len(got) != 0 {
		t.Errorf("inactive cap below threshold reported: %+v", got)
	}
}

func TestInternalTurnsRemainTokensAndRelayFallbackIsOnce(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	five, seven := 101., 202.
	us := []Usage{{Window: usage.Window5h, Label: "last 5 h", Fresh: 11, CacheRead: 5, Out: 9, Unpriced: 25, CostUSD: &five}, {Window: usage.Window7d, Label: "last 7 d", Fresh: 20, CacheRead: 10, Out: 8, Unpriced: 38, CostUSD: &seven}}
	a := AccountUsage{Key: "private@/demo", Kind: usage.KindInternal, Provider: "private", Harness: usage.Pi, Active: true, Workers: []WorkerUsage{{Session: "demo", Handle: "worker", Usage: us}}, Other: us, OtherSessions: 1, Models: []ModelUsage{{Model: "private", Harness: usage.Pi, Usage: us}}}
	v := &UsageView{Fleet: us, FleetByKind: []FleetKind{{Kind: usage.KindInternal, Usage: us}}, FleetModels: []ModelUsage{{Model: "private", Harness: usage.Pi, Usage: us}}, Accounts: []AccountUsage{a}, SeatTurns: []SeatTurns{{Handle: "worker", Session: "demo", DoorbellTurns: 1, DoorbellCost: &five, OwnerCost: &seven}}}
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
	// Review of the Usage page: the cost cell of an internal model repeated
	// the tokens of the Tokens column beside it, with the name of the window.
	if m := p.Models; len(m) != 1 || m[0].Fresh != "20" || m[0].Cached != "10" || m[0].Output != "8" || m[0].Cost != "" {
		t.Errorf("internal model lacks tokens, or repeats them as a cost: %+v", p.Models)
	}
	var html bytes.Buffer
	if err := WriteHTML(&html, withTestLabelKeyModel(Model{Usage: v, GeneratedAt: now}), "cost"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html.String(), "unpriced") || strings.Contains(html.String(), "$101.00") {
		t.Errorf("serialized internal page has price warning: %s", html.String())
	}
	relay := AccountUsage{Key: "anthropic:relay", Kind: usage.KindSubscription, Harness: usage.Claude, Limits: []usage.Limit{{Kind: "unknown", Reason: "limit unknown (status line relay off)"}}}
	page := buildCostPage(&UsageView{Fleet: us, Accounts: []AccountUsage{relay}}, now)
	var text strings.Builder
	writeUsage(&text, Model{Usage: &UsageView{Fleet: us, Accounts: []AccountUsage{relay}}, GeneratedAt: now})
	for got, phrase := range map[string]string{fmt.Sprint(page.Limits): "does not send its plan use to the board", text.String(): "No pre-limit quota reading"} {
		if n := strings.Count(got, phrase); n != 1 {
			t.Errorf("relay disclosure = %d in %s", n, got)
		}
	}
}

func TestTypedPublicationRetainsTrailingModels(t *testing.T) {
	m, now := liveBoardUsage(t)
	m.Usage.Accounts[0].Kind = usage.KindSubscription
	m.Usage.FleetByKind = []FleetKind{{Kind: usage.KindSubscription, Usage: m.Usage.Fleet}}
	if got, _ := windowOf(m.Usage.FleetModels[0].Usage, usage.Window7d); got.Out != 1010 {
		t.Fatalf("published trailing model = %d output", got.Out)
	}
	page := buildCostPage(m.Usage, now)
	if len(page.Models) != 1 || page.Models[0].Output != "1.0K" {
		t.Fatalf("rendered trailing model = %+v", page.Models)
	}
}

// lf55 owner acceptance: show comparable allowances tightest first, key each
// account once, and keep a past harness reset only in the account detail.
func TestCostViewOrdersCurrentAllowancesAndOmitsEmptySeats(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Minute), now.Add(time.Hour)
	sample := func(key, used string, reset *time.Time) AccountUsage {
		return AccountUsage{Key: key, Provider: "openai", Kind: usage.KindSubscription, Active: true, Limits: []usage.Limit{{
			Kind: "cap", Source: appServer, Used: used, Cap: "100", AsOf: now, ResetsAt: reset,
		}}}
	}
	expired := sample("openai:old12345", "99", &past)
	loose := sample("openai:wide1234", "41.3333", &future)
	tight := sample("openai:tight123", "92.3333", &future)
	// zrqx: the residual row reported a disconnected status line even after a reading.
	anon := AccountUsage{Key: "anthropic@/example/home#unattributed", Harness: usage.Claude, Provider: "anthropic", Unattributed: true, Limits: []usage.Limit{{Kind: "unknown", Source: "none"}}}
	v := &UsageView{Fleet: []Usage{{Window: usage.Window7d}}, FleetByKind: []FleetKind{{Kind: usage.KindSubscription}}, Accounts: []AccountUsage{expired, loose, tight, anon}}
	var b strings.Builder
	if err := WriteViewText(&b, withTestLabelKeyModel(Model{Usage: v, GeneratedAt: now}), "cost"); err != nil {
		t.Fatal(err)
	}
	text := b.String()
	var lead string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "quota:") {
			lead = line
			break
		}
	}
	wantTight := "openai #tight123 · spend cap · 8% left, resets " + resetTime(future, now)
	wantLoose := "openai #wide1234 · spend cap · 59% left, resets " + resetTime(future, now)
	if !strings.HasPrefix(lead, "quota: "+wantTight+" · "+wantLoose) || strings.Contains(lead, "old12345") {
		t.Errorf("quota = %q", lead)
	}
	publicAnonKey := publicAccountUsageKey(testLabelKey, anon)
	if strings.Contains(text, "by seat (") || !strings.Contains(text, "reported reset was "+resetTime(past, now)) || !strings.Contains(text, "["+publicAnonKey+"]: sessions with no account mark") || strings.Count(text, publicAnonKey) != 1 || strings.Contains(text, anon.Key) {
		t.Errorf("cost detail = %s", text)
	}
	html := fmt.Sprint(buildCostPage(v, now).Limits)
	if strings.Contains(html, "terminal status line not wired") || !strings.Contains(html, "sessions with no account mark") {
		t.Errorf("unattributed account detail = %s", html)
	}
}
