package board

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// pageCost is the Cost view: the fleet's list-price sentence, the spend per
// model and per seat over the longest window, and each account's limits.
// Every figure is the text view's wording of the published usage view.
type pageCost struct {
	Headline      string
	Notes         []string
	Window        string
	Models, Seats []pageCostRow
	Limits        []pageCostLimit
	ModelsEmpty   string
	SeatsEmpty    string
	HasUsage      bool
	// Cost owns these disclosures, next to the usage facts they describe.
	Fleet         string
	OtherSessions []string
	// Turns is the table of turns a mail alert started, one row per
	// measured seat, and its muted line of what is not in it.
	Turns      []pageTurnRow
	TurnsEmpty string
	TurnsNote  string
	TurnsTotal *pageTurnTotal
}

// pageTurnRow is one seat's line of the turns table.
type pageTurnRow struct {
	Name, Meta string
	Turns      string
	Cost       string
	Share      string
	Median     string
	Owner      string
	OrMore     bool
}

// pageTurnTotal is the turns table's totals row: the sum over the seat
// rows, what the table's figures cover.
type pageTurnTotal struct {
	Turns  string
	Cost   string
	Owner  string
	OrMore bool
}

// pageCostRow is one table row. Meta is a seat row's session and harness
// line. Share is the row's part of its table's priced total, empty for a row
// with no price. OrMore marks the row's cost a lower bound; the headline
// said the uncertainty once, so the cell only adds the two words.
type pageCostRow struct {
	Name, Meta, Harness, Cost, Share string
	Fresh, Cached, Output            string
	Cost5h, Context, CacheShare      string
	OrMore, OrMore5h                 bool
	Other                            bool
}

// pageCostLimit is one account and its limits, one line each. Detail is the
// account's home path, which is not a headline; the page puts it in Details.
// Group identifies the first row in the ordered provider grouping.
type pageCostLimit struct {
	Group   bool
	Account string
	Detail  string
	Lines   []pageLimitLine
}

type pageLimitLine struct {
	Text    string
	Reached bool
}

func buildCostPage(u *UsageView, now time.Time) pageCost {
	p := pageCost{Headline: fleetCostHeadline(u, now), Window: windowName(usage.Window7d)}
	if u == nil || len(u.Fleet) == 0 {
		return p
	}
	if !u.HeldSince.IsZero() {
		p.Notes = append(p.Notes, "Figures from the last complete read at "+u.HeldSince.Local().Format("15:04")+"; the newest read was partial.")
	}
	if splitsUsageKinds(u) {
		p.Notes = append(p.Notes, "No dollar total across account kinds. A subscription is not billed this way.")
	}
	p.HasUsage = true
	longest := u.Fleet[len(u.Fleet)-1]
	p.Window = clean(windowName(longest.Window))
	accounts := faceAccounts(u.Accounts)
	partial := slices.ContainsFunc(u.Fleet, func(w Usage) bool { return w.Partial })
	note := "A subscription is not billed this way."
	if u.PricesAsOf != "" {
		note = "Prices as of " + clean(u.PricesAsOf) + ". " + note
	}
	p.Notes = append(p.Notes, note)
	if splitsUsageKinds(u) {
		p.Notes = append(p.Notes, "Model rows retain their trailing windows; figures are labeled by account kind. Subscription estimates and metered charges are never added or shared.")
	}

	if partial {
		// One muted note names the lower bounds for every figure marked
		// "or more" below, with the harnesses whose files were not all read.
		var names []string
		seen := map[string]bool{}
		for _, a := range u.Accounts {
			if !a.Partial || seen[a.Harness] {
				continue
			}
			seen[a.Harness] = true
			names = append(names, harnessLabel(a.Harness))
		}
		note := "this snapshot did not read every session file"
		if len(names) > 0 {
			note = "this snapshot did not read every " + strings.Join(names, ", ") + " session file"
		}
		p.Notes = append(p.Notes, "Lower bounds: "+note+". Figures marked “or more” count only the files it read.")
	}
	if n := longest.Unpriced; n > 0 {
		if len(u.FleetByKind) == 0 || u.FleetByKind[0].Kind != usage.KindInternal {
			p.Notes = append(p.Notes, si(n)+" tokens of a model with no price are not counted.")
		}
	}

	var models []Usage
	modelUsage := trailingModels(u)
	for _, mu := range modelUsage {
		w, ok := windowOf(mu.Usage, longest.Window)
		if !ok {
			continue
		}
		row := pageCostRow{Name: clean(modelName(mu.Model)), Harness: harnessLabel(mu.Harness), Fresh: si(w.Fresh), Cached: si(w.CacheRead), Output: si(w.Out)}
		if splitsUsageKinds(u) {
			row.Harness += " · " + kindPhrase(modelKind(mu, accounts))
		}
		if splitsUsageKinds(u) && len(u.FleetByKind) > 1 {
			row.Cost = "no kind-safe total"
		} else if modelIsInternal(mu, accounts) && splitsUsageKinds(u) {
			row.Cost = tokenFigure(mu.Usage)
		} else {
			row.Cost = clean(costFigure(w))
			row.OrMore = w.Partial && w.CostUSD != nil
		}
		models = append(models, w)
		p.Models = append(p.Models, row)
	}
	if splitsUsageKinds(u) && len(u.FleetByKind) > 1 {
		// With a mixed-kind publication no per-kind trailing total exists;
		// withhold all model money rather than a made-up global share.
		for i := range p.Models {
			p.Models[i].Cost = "no kind-safe total"
		}
	} else {
		setShares(p.Models, models)
	}
	p.ModelsEmpty = "No spend per model is recorded in this snapshot."

	type seat struct {
		key       usage.RosterKey
		kind      usage.AccountKind
		account   string
		harnesses []string
		usage     []Usage
	}
	var seats []*seat
	index := map[string]*seat{}
	for _, a := range accounts {
		for _, wk := range a.Workers {
			key := usage.RosterKey{Session: wk.Session, Handle: wk.Handle}
			indexKey := key.Session + "\x00" + key.Handle
			if splitsUsageKinds(u) {
				indexKey += "\x00" + a.Key
			}
			s := index[indexKey]
			if s == nil {
				s = &seat{key: key, kind: a.Kind, account: a.Key}
				index[indexKey] = s
				seats = append(seats, s)
			}
			if h := harnessLabel(a.Harness); !containsString(s.harnesses, h) {
				s.harnesses = append(s.harnesses, h)
			}
			s.usage = sumUsage(s.usage, wk.Usage)
		}
	}
	// Seats are listed by cost, largest first, as the text view lists them.
	sort.SliceStable(seats, func(i, j int) bool {
		a, _ := windowOf(seats[i].usage, longest.Window)
		b, _ := windowOf(seats[j].usage, longest.Window)
		return dollarsOf(a) > dollarsOf(b)
	})
	var seatUsage []Usage
	var rowKinds []usage.AccountKind
	for _, s := range seats {
		w, _ := windowOf(s.usage, longest.Window)
		meta := clean(s.key.Session) + " · " + strings.Join(s.harnesses, ", ")
		if splitsUsageKinds(u) {
			meta += " · " + kindPhrase(s.kind) + " · " + s.account
		}
		row := pageCostRow{Name: clean(s.key.Handle), Meta: meta, OrMore: w.Partial && w.CostUSD != nil}
		if s.kind == usage.KindInternal && splitsUsageKinds(u) {
			row.Cost = tokenFigure(s.usage)
			row.OrMore = false
		} else {
			row.Cost = clean(seatCostFigure(w))
			if splitsUsageKinds(u) {
				row.Cost = kindPhrase(s.kind) + " · " + row.Cost
			}
		}
		if w5, ok := windowOf(s.usage, usage.Window5h); ok {
			row.Cost5h = clean(seatCostFigure(w5))
			if s.kind == usage.KindInternal && splitsUsageKinds(u) {
				row.Cost5h = tokenFigure([]Usage{w5})
				row.OrMore5h = false
			} else {
				row.OrMore5h = w5.Partial && w5.CostUSD != nil
			}
			if !w5.LastAt.IsZero() && w5.LastContextTokens > 0 {
				row.Context = si(w5.LastContextTokens) + ", " + age(now.Sub(w5.LastAt)) + " ago"
			}
			row.CacheShare, _ = cacheReadShare(w5)
		}
		p.Seats = append(p.Seats, row)
		seatUsage = append(seatUsage, w)
		rowKinds = append(rowKinds, s.kind)
	}
	for _, a := range accounts {
		if a.OtherSessions == 0 {
			continue
		}
		w, _ := windowOf(a.Other, longest.Window)
		// The harness word stays in the row: accounts of different harnesses
		// are otherwise indistinguishable lines of "N sessions".
		row := pageCostRow{Name: "Other sessions", Meta: harnessLabel(a.Harness) + " · " + strconv.Itoa(a.OtherSessions) + " session" + plural(a.OtherSessions), Cost: clean(seatCostFigure(w)), OrMore: w.Partial && w.CostUSD != nil, Other: true}
		if a.Kind == usage.KindInternal {
			row.Cost = "tokens only"
			row.Cost5h = "tokens only"
			row.OrMore = false
			row.OrMore5h = false
		}
		if splitsUsageKinds(u) {
			row.Meta += " · " + kindPhrase(a.Kind) + " · " + a.Key
		}
		if a.Unattributed {
			row.Name = a.Provider + " unattributed sessions"
		}
		w5, has5h := windowOf(a.Other, usage.Window5h)
		if a.Kind == usage.KindInternal {
			row.Cost = tokenFigure(a.Other)
			row.Cost5h = "tokens only"
			row.OrMore, row.OrMore5h = false, false
			if has5h {
				row.Cost5h = tokenFigure([]Usage{w5})
			}
		} else if has5h {
			row.Cost5h = clean(seatCostFigure(w5))
			row.OrMore5h = w5.Partial && w5.CostUSD != nil
			row.CacheShare, _ = cacheReadShare(w5)
		}
		p.Seats = append(p.Seats, row)
		seatUsage = append(seatUsage, w)
		rowKinds = append(rowKinds, a.Kind)
	}
	seatModels := make([]ModelUsage, len(seatUsage))
	for i := range seatUsage {
		seatModels[i].Usage = []Usage{seatUsage[i]}
	}
	if splitsUsageKinds(u) {
		setKindShares(p.Seats, seatUsage, rowKinds)
	} else {
		setShares(p.Seats, seatUsage)
	}
	p.SeatsEmpty = "No spend is recorded for a seat in this snapshot."

	buildTurnsTable(&p, u)
	provider := ""
	for _, a := range orderedAccounts(u.Accounts) {
		name := accountProvider(a)
		pl := pageCostLimit{Group: name != provider, Account: clean(accountProvider(a) + " " + accountLabel(a) + accountState(a, now)), Detail: clean("key: " + a.Key)}
		provider = name
		if len(a.Limits) == 0 {
			pl.Lines = append(pl.Lines, pageLimitLine{Text: limitsLine(nil, now, a.Harness)})
		}
		const noReading = "No pre-limit quota reading (terminal status line not wired)"
		for _, l := range a.Limits {
			text := strings.TrimSuffix(limitsLine([]usage.Limit{l}, now, a.Harness), " · "+noReading)
			pl.Lines = append(pl.Lines, pageLimitLine{Text: clean(text), Reached: l.Kind == "reached" && !l.Past})
		}
		if a.Harness == usage.Claude && len(a.Limits) > 0 && !hasClaudeStatusline(a.Limits) {
			pl.Lines = append(pl.Lines, pageLimitLine{Text: noReading})
		}
		if l := accountCostFigure(a); l != "" {
			pl.Lines = append(pl.Lines, pageLimitLine{Text: l})
		}
		if a.Kind == usage.KindUnknown {
			pl.Lines = append(pl.Lines, pageLimitLine{Text: "Set usage.accounts[" + clean(a.Key) + "] to declare its billing kind."})
		}

		p.Limits = append(p.Limits, pl)
	}
	return p
}

// setShares gives each priced row its part of the rows' priced total, as a
// percent with one decimal; a priced row of a zero total has 0.0%. Only an
// unpriced row has no share.
func setShares(rows []pageCostRow, us []Usage) {
	total := 0.0
	for _, u := range us {
		total += dollarsOf(u)
	}
	for i, u := range us {
		if u.CostUSD == nil {
			continue
		}
		share := 0.0
		if total > 0 {
			share = 100 * dollarsOf(u) / total
		}
		rows[i].Share = strconv.FormatFloat(share, 'f', 1, 64) + "%"
	}
}

// windowOf is the usage of one window, by name.
func windowOf(us []Usage, window string) (Usage, bool) {
	for _, u := range us {
		if u.Window == window {
			return u, true
		}
	}
	return Usage{}, false
}

// tokensOnly sums no money and lists each window's own token counts.
func tokensOnly(us []Usage) string {
	var parts []string
	for _, u := range us {
		parts = append(parts, windowName(u.Window)+" "+si(u.Fresh)+" fresh, "+si(u.CacheRead)+" cached, "+si(u.Out)+" output")
	}
	return strings.Join(parts, " · ")
}

func fleetWindowFigures(us []Usage) string {
	var parts []string
	for _, u := range us {
		parts = append(parts, windowName(u.Window)+" "+costFigure(u)+costOrMore(u))
	}
	return strings.Join(parts, " · ")
}

// fleetWindowPhrase names a trailing fleet window in a sentence.
func fleetWindowPhrase(w string) string {
	if w == usage.Window5h {
		return "the last 5 h"
	}
	return clean(windowName(w))
}

// harnessLabel names a harness as the Floor does, or by its key when the
// Floor prints no label for it.
func harnessLabel(h string) string {
	if name := harnessName(h); name != "" {
		return clean(name)
	}
	return clean(h)
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// splitsUsageKinds keeps an ordinary undeclared home on the established
// Cost face. A declared kind separates its money/token facts instead.
func splitsUsageKinds(u *UsageView) bool {
	return u != nil && len(u.FleetByKind) > 0 && !legacyUsageFace(u)
}

// legacyUsageFace preserves the established one-home, undeclared account
// projection. A typed or split-kind projection includes the account face.
func legacyUsageFace(u *UsageView) bool {
	return len(u.FleetByKind) == 0 || len(u.FleetByKind) == 1 && u.FleetByKind[0].Kind == usage.KindUnknown
}

func hasTypedAccount(u *UsageView) bool {
	if u == nil {
		return false
	}
	for _, a := range u.Accounts {
		if a.Kind != usage.KindUnknown {
			return true
		}
	}
	return false
}

// faceAccounts provides the cost face's account projection without
// changing the persisted account-kind totals. Internal model charges are
// token measurements, not a wallet figure; no dollars join its row totals.
func faceAccounts(accounts []AccountUsage) []AccountUsage {
	out := append([]AccountUsage(nil), accounts...)
	for i := range out {
		a := &out[i]
		if a.Kind != usage.KindInternal {
			continue
		}
		a.Workers = append([]WorkerUsage(nil), a.Workers...)
		for j := range a.Workers {
			u := append([]Usage(nil), a.Workers[j].Usage...)
			for k := range u {
				u[k].CostUSD, u[k].CostKind = nil, ""
			}
			a.Workers[j].Usage = u
		}
		a.Other = append([]Usage(nil), a.Other...)
		for k := range a.Other {
			a.Other[k].CostUSD, a.Other[k].CostKind = nil, ""
		}
	}
	return out
}

func fleetCostHeadline(u *UsageView, now time.Time) string {
	if u == nil || len(u.Fleet) == 0 {
		return fleetCostHeadlineWithoutQuota(u)
	}
	if quota := quotaHeadline(u.Accounts, now); quota != "" {
		return quota + ". " + fleetCostHeadlineWithoutQuota(u)
	}
	return fleetCostHeadlineWithoutQuota(u)
}

func fleetCostHeadlineWithoutQuota(u *UsageView) string {
	if u == nil || len(u.Fleet) == 0 {
		return "No token usage is recorded in this snapshot."
	}
	if splitsUsageKinds(u) {
		var parts []string
		for _, row := range u.FleetByKind {
			switch row.Kind {
			case usage.KindSubscription:
				parts = append(parts, "Subscription limits below; estimated list-price equivalent · not billed: "+fleetWindowFigures(row.Usage))
			case usage.KindMetered:
				parts = append(parts, "Metered: "+fleetWindowFigures(row.Usage))
			case usage.KindInternal:
				parts = append(parts, "Internal: "+tokensOnly(row.Usage)+" tokens only")
			case usage.KindUnknown:
				parts = append(parts, "Unknown: "+tokensOnly(row.Usage)+" tokens; estimate "+fleetWindowFigures(row.Usage))
			}
		}
		partsText := strings.Join(parts, ". ")
		return partsText + "."
	}
	var figures []string
	priced, partial := false, false
	for _, w := range u.Fleet {
		priced = priced || w.CostUSD != nil || w.Unknown != ""
		partial = partial || w.Partial
		// The unpriced tokens are named once, under the sentence.
		w.Unpriced = 0
		figures = append(figures, clean(costFigure(w))+" in "+fleetWindowPhrase(w.Window))
	}
	if !priced {
		return "No token spend in this snapshot has a price."
	}

	if partial {
		// The uncertainty is said once, in the sentence.
		figures[0] = "at least " + figures[0]
	}
	return "List-price equivalent: " + strings.Join(figures, ", ") + "."
}

// longestWindow names the longest window of the fleet, "7d" unless the
// snapshot has none.
func longestWindow(u *UsageView) string {
	if len(u.Fleet) == 0 {
		return usage.Window7d
	}
	return u.Fleet[len(u.Fleet)-1].Window
}

// buildTurnsTable writes the turns table: per seat, the turns a mail alert
// started, their cost, their share of the seat's cost, the median cost of
// one, and the turns the person started. A seat with usage rows and no
// prompt events is named in the note, never shown as a zero.
func buildTurnsTable(p *pageCost, u *UsageView) {
	if len(u.SeatTurns) == 0 && len(u.TurnCoverage) == 0 {
		return
	}
	p.TurnsEmpty = "No seat has prompt records in this snapshot."
	// A seat's total cost for the share: the seat rows of the by-seat
	// table, keyed the same way.
	totals := map[string]float64{}
	for _, a := range faceAccounts(u.Accounts) {
		for _, wk := range a.Workers {
			w, ok := windowOf(wk.Usage, longestWindow(u))
			if !ok {
				continue
			}
			k := wk.Session + "\x00" + wk.Handle
			totals[k] += dollarsOf(w)
		}
	}
	for _, st := range u.SeatTurns {
		row := pageTurnRow{Name: clean(st.Handle), Meta: clean(st.Session)}
		row.Turns = strconv.Itoa(st.DoorbellTurns)
		row.Cost = costOrNone(st.DoorbellCost)
		// A figure is a lower bound when a turn had no priced response
		// or a session of the seat was not measured.
		row.OrMore = (st.DoorbellTurns > 0 && st.DoorbellCost == nil) || st.Unmeasured > 0 || st.DoorbellUnpriced > 0 || st.OwnerUnpriced > 0
		k := st.Session + "\x00" + st.Handle
		if st.DoorbellUnpriced == 0 && st.OwnerUnpriced == 0 && st.Unmeasured == 0 && st.DoorbellCost != nil && totals[k] > 0 {
			row.Share = shareWords(100 * *st.DoorbellCost / totals[k])
		}
		if st.DoorbellMedian != nil {
			row.Median = dollars(*st.DoorbellMedian)
		}
		row.Owner = strconv.Itoa(st.OwnerTurns)
		kind, money := turnMoney(u, st)
		if !money {
			row.Cost, row.Share, row.Median = "—", "", "—"
			if kinds := seatKinds(u, st); len(kinds) == 1 && kinds[0] == usage.KindInternal {
				row.Cost = workerTokens(st, u.Accounts)
			}
		} else {
			if kind == usage.KindSubscription && row.Cost != "none" {
				row.Cost = "estimate · " + row.Cost
			}
			if st.DoorbellUnpriced > 0 || st.OwnerUnpriced > 0 || st.Unmeasured > 0 {
				if row.Cost != "none" {
					row.Cost += " (lower bound)"
				}
			}
			if st.OwnerCost != nil {
				row.Owner += " · " + dollars(*st.OwnerCost)
				if kind == usage.KindSubscription {
					row.Owner += " (estimate)"
				}
				if st.OwnerUnpriced > 0 || st.Unmeasured > 0 {
					row.Owner += " (lower bound)"
				}
			}
		}
		p.Turns = append(p.Turns, row)
	}
	// The totals row: the sum over the seat rows, marked "or more" when
	// any seat's figure is a lower bound.
	if len(p.Turns) > 0 {
		turns, owner := 0, 0
		for _, st := range u.SeatTurns {
			turns += st.DoorbellTurns
			owner += st.OwnerTurns
		}
		figures, partial, withheld := turnFigures(u, false, "")
		if turns > 0 {
			tot := &pageTurnTotal{Turns: strconv.Itoa(turns), Owner: strconv.Itoa(owner), OrMore: partial || withheld,
				Cost: turnFiguresText(figures, partial, withheld)}
			if tot.Cost == "" {
				tot.Cost = "none"
			}
			p.TurnsTotal = tot
		}
	}
	// One muted line under the table: what it does not include.
	var note []string
	note = append(note, "A mail alert delivered by a hook into a running turn starts no turn and is not counted.")
	var unmeasuredSeats []string
	for _, st := range u.SeatTurns {
		if st.Unmeasured > 0 {
			unmeasuredSeats = append(unmeasuredSeats, st.Handle)
		}
	}
	if len(unmeasuredSeats) > 0 {
		note = append(note, "Not measured: sessions of "+strings.Join(unmeasuredSeats, ", ")+" whose records hold no prompt rows, so these figures are lower bounds.")
	}
	if len(u.TurnCoverage) > 0 {
		var names []string
		for _, h := range u.TurnCoverage {
			names = append(names, harnessLabel(h))
		}
		note = append(note, "Not measured: sessions of no listed seat whose records hold no prompt rows ("+strings.Join(names, ", ")+").")
	}
	if u.Fleet[len(u.Fleet)-1].Partial {
		note = append(note, "Figures marked \u201cor more\u201d count only the files this snapshot read.")
	}
	p.TurnsNote = strings.Join(note, " ")
}

// costOrNone prints a cost, or "none" for a class with no priced turn.
func costOrNone(c *float64) string {
	if c == nil {
		return "none"
	}
	return dollars(*c)
}

// shareWords is a share of a seat's cost, one decimal.
func shareWords(pct float64) string {
	if pct >= 99.95 {
		return "all"
	}
	return strconv.FormatFloat(pct, 'f', 1, 64) + "%"
}
