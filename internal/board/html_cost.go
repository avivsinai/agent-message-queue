package board

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	facts "github.com/avivsinai/agent-message-queue/usage"
)

const noTokenUsageNote = "No token usage is recorded in this snapshot."

// pageCost is the Cost view: the fleet's list-price sentence, the spend per
// model and per seat over the longest window, and each account's limits.
// Figures use the text view's wording of the published usage view; account
// names and unknown limits use page words (pageUnknownLimit).
type pageCost struct {
	Outcomes modelsPage
	Headline string
	// Prices is the page's one prices sentence; the page shows it when
	// the machine total does not carry its own.
	Prices      string
	FleetTokens string
	Kinds       []pageCostKind
	// Notes are the lines that qualify the reading itself and stay in view:
	// a sentence that makes the lead figure a lower bound is always one of
	// them. About holds the sentences on how the figures are counted; the
	// page folds them under the lead sentence.
	Notes, About  []string
	Window        string
	Models, Seats []pageCostRow
	Limits        []pageCostLimit
	ModelsEmpty   string
	SeatsEmpty    string
	NoUsage       string
	HasUsage      bool
	WindowNotice  string
	ProjectSource string
	// Cost owns these disclosures, next to the usage facts they describe.
	Fleet         string
	OtherSessions []string
	// Turns is the table of turns a mail alert started, one row per
	// measured seat, and its muted line of what is not in it.
	Turns      []pageTurnRow
	TurnsEmpty string
	TurnsNote  string
	// TurnsPartial is the sentence of the status face for a partial read.
	TurnsPartial string
	TurnsTotal   *pageTurnTotal
	Machine      pageMachineHistory
}

type pageCostKind struct {
	Label, Note string
	Windows     []pageKindWindow
}

type pageKindWindow struct {
	Figure, Tokens string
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

// Figure and Bound are the cost cell of a turns row on the page: the figure,
// and whether the muted "or more" follows it. In this table a lower bound
// comes from tokens with no price, a session that was not measured or the
// prompt cap, never from a file that was not read.
func (r pageTurnRow) Figure() string   { return turnFigure(r.Cost, r.Turns, r.OrMore) }
func (r pageTurnRow) Bound() bool      { return r.OrMore && turnPriced(r.Cost) }
func (t pageTurnTotal) Figure() string { return turnFigure(t.Cost, t.Turns, t.OrMore) }
func (t pageTurnTotal) Bound() bool    { return t.OrMore && turnPriced(t.Cost) }

// turnPriced says the cell holds a figure and not the mark of no figure.
func turnPriced(cost string) bool { return cost != "none" && cost != "—" }

// turnFigure prints "no price" for alert turns that have no figure, and
// nothing for a row with no alert turn. A figure that the "or more" line
// follows does not also say "(lower bound)".
func turnFigure(cost, turns string, orMore bool) string {
	if !turnPriced(cost) {
		if turns == "0" {
			return ""
		}
		return "no price"
	}
	if orMore {
		return strings.TrimSuffix(cost, " (lower bound)")
	}
	return cost
}

// pageCostRow is one table row. Meta is a seat row's session and harness
// line. Share is the row's part of its table's priced total, empty for a row
// with no price. Cost and Cost5h are one figure each; CostNotes and
// Cost5hNotes are the muted lines that qualify it. OrMore marks a cost a
// lower bound and becomes one of those lines. Context, CacheShare and
// CacheWrites are the row's line in the folded context and cache table.
type pageCostRow struct {
	Name, Meta, Harness, Cost, Share string
	Fresh, Cached, Output            string
	Cost5h, Context, CacheShare      string
	ContextAge, CacheWrites          string
	CostNotes, Cost5hNotes           []string
	CacheNotes                       []string
	OrMore, OrMore5h                 bool
	Other                            bool
}

// pageLowerBound is the muted line under a figure that counts only the
// session files the snapshot read.
const pageLowerBound = "or more: some files not read"

// pageNoUse is the figure of a window that counted no token and no amount.
// The page prints it muted; "$0.00" is left for tokens whose price is zero.
const pageNoUse = "no use"

func usedNothing(u Usage) bool {
	return u.Unknown == "" && u.In+u.CacheRead+u.CacheWrite+u.Out+u.Fresh+u.Unpriced+u.ListPriceUnpriced == 0 &&
		(u.CostUSD == nil || *u.CostUSD == 0) && (u.ListPriceUSD == nil || *u.ListPriceUSD == 0)
}

// pageTokens counts the tokens of one window. The column or the line that
// holds it names the window.
func pageTokens(u Usage) string {
	if usedNothing(u) {
		return pageNoUse
	}
	return windowTokenCounts(u) + " tokens"
}

// pageCostCell is one cost cell of an account of this billing kind: the one
// figure, and the plain-word lines that qualify it. The lines name the kind of
// a figure that is not a list price, tokens with no price, a lower bound, and
// the amount that the program recorded itself.
func pageCostCell(kind usage.AccountKind, u Usage, seat, orMore bool) (string, []string) {
	if usedNothing(u) {
		if u.Partial {
			return pageNoUse, []string{pageLowerBound}
		}
		return pageNoUse, nil
	}
	shown := costFaceUsage(kind, u)
	figure, notes := pageFigure(shown, seat)
	recorded := usesListPrice(kind) && hasRecordedCost(u)
	if orMore || recorded && costOrMore(shown) != "" {
		notes = append(notes, pageLowerBound)
	}
	if recorded {
		native := u
		native.Unpriced = 0 // the figure above names its tokens with no price once.
		amount, words := pageFigure(native, false)
		notes = append(notes, strings.Join(append([]string{"recorded", amount}, words...), " "))
	}
	return figure, notes
}

// pageFigure is a usage row's amount and what qualifies it. A row with tokens
// and no cost has no amount: an agent row then counts its tokens.
func pageFigure(u Usage, seat bool) (string, []string) {
	if u.CostUSD == nil || u.Unknown != "" {
		if seat {
			return seatCostFigure(u), nil
		}
		return costFigure(u), nil
	}
	var notes []string
	if u.CostKind != "" && u.CostKind != usage.ListPrice {
		notes = append(notes, clean(costKindWords(u.CostKind)))
	}
	if u.Unpriced > 0 {
		notes = append(notes, si(u.Unpriced)+" tokens have no price")
	}
	return dollars(*u.CostUSD), notes
}

// costKindWords says in plain words what a figure that is not a list price is.
func costKindWords(kind string) string {
	switch kind {
	case "catalog estimate":
		return "at catalog prices"
	case "provider-billed":
		return "billed by the provider"
	}
	return kind
}

// pageCacheWrites is a row's cache-write tokens: the total, and one line for
// each cache lifetime only where the record names a lifetime. An internal
// account's lines are tokens only, and a price that is not the program's own
// record says that it is a list price. unsplit reports tokens with no named
// lifetime at all.
func pageCacheWrites(u Usage, kind usage.AccountKind) (total string, notes []string, unsplit bool) {
	w5m, w1h, unknown := cacheWriteBreakdown(u)
	if w5m+w1h+unknown == 0 {
		return "", nil, false
	}
	if w5m+w1h > 0 {
		listPrice := ""
		if hasRecordedCost(u) {
			listPrice = " list price"
		}
		lifetime := func(label string, tokens, unpriced int64, usd *float64) {
			if tokens <= 0 {
				return
			}
			line := label + si(tokens)
			switch {
			case kind == usage.KindInternal:
			case usd == nil:
				line += " (not priced)"
			case unpriced > 0:
				line += " (" + dollars(*usd) + listPrice + " + " + si(unpriced) + " not priced)"
			default:
				line += " (" + dollars(*usd) + listPrice + ")"
			}
			notes = append(notes, line)
		}
		lifetime("kept 5 min: ", w5m, u.CacheWrite5mUnpriced, u.CacheWrite5mListPriceUSD)
		lifetime("kept 1 h: ", w1h, u.CacheWrite1hUnpriced, u.CacheWrite1hListPriceUSD)
		if unknown > 0 {
			notes = append(notes, "time not recorded: "+si(unknown))
		}
	}
	if u.Partial {
		notes = append(notes, pageLowerBound)
	}
	return si(w5m + w1h + unknown), notes, w5m+w1h == 0
}

// CacheRows are the agent rows that have a context or cache reading.
func (p pageCost) CacheRows() []pageCostRow {
	var rows []pageCostRow
	for _, r := range p.Seats {
		if r.Context != "" || r.CacheShare != "" || r.CacheWrites != "" {
			rows = append(rows, r)
		}
	}
	return rows
}

// ShowCost5h says the agent table has a 5 h column beside the column of the
// longest window. A snapshot whose longest window is 5 h has the one column.
func (p pageCost) ShowCost5h() bool { return p.Window != windowName(usage.Window5h) }

// NoSpend says the snapshot was read and holds no spend for a table: the
// page then shows one empty block in place of its tables.
func (p pageCost) NoSpend() bool {
	return p.HasUsage && len(p.Seats) == 0 && len(p.Models) == 0 && !p.Machine.ShowTotals
}

// AboutLines are the sentences under "About these figures": what the tables
// count, the price date, and what the lead figure leaves out.
func (p pageCost) AboutLines() []string {
	var lines []string
	if p.ProjectSource != "" && (len(p.Seats)+len(p.Models) > 0 || p.Machine.ShowTotals) {
		lines = append(lines, p.ProjectSource)
	}
	if p.Prices != "" && !p.Machine.ShowTotals {
		lines = append(lines, p.Prices)
	}
	return append(lines, p.About...)
}

// pageCostLimit is one account in the total card: its page name, plan and
// state, and its limit readings.
type pageCostLimit struct {
	Plan    string
	Account string
	State   string
	Lines   []pageLimitLine
	// KindKey is the board setting that declares the account's billing kind,
	// set only while the kind is unknown. The page puts it in a Copy button.
	KindKey string
}

// Plain says the account has no reading of what is left and no reached
// limit: the page prints its name and the reason on one line.
func (l pageCostLimit) Plain() bool { return !hasRemaining(l) }

type pageLimitLine struct {
	Remaining *quotaRemaining
	Text      string
	Reached   bool
}

// planLeft is the first reading of what is left in a plan, in the order of
// the page: the account, then the figure the page prints on its meter. It is
// "" when no account has a reading.
func (p pageCost) planLeft() string {
	for _, limit := range p.Limits {
		for _, line := range limit.Lines {
			if line.Remaining != nil {
				return limit.Account + ": " + line.Remaining.Label()
			}
		}
	}
	return ""
}

// noUsageNote says why a face has no token usage to show.
func noUsageNote(u *UsageView) string {
	if u != nil && u.NotReadWhy != "" {
		return u.NotReadWhy
	}
	return noTokenUsageNote
}

func buildCostPage(u *UsageView, now time.Time) pageCost {
	p := pageCost{Window: windowName(usage.Window7d), Limits: accountLimitPages(u, now), NoUsage: noUsageNote(u)}
	// What is left in a plan leads: an account with a reading of it, or with
	// a limit that it reached, comes first.
	sort.SliceStable(p.Limits, func(i, j int) bool { return hasRemaining(p.Limits[i]) && !hasRemaining(p.Limits[j]) })
	if splitsUsageKinds(u) && len(u.Fleet) > 0 {
		p.FleetTokens = tokensOnly(u.Fleet)
		p.Kinds = fleetKindRows(u.FleetByKind)
	} else {
		p.Headline = fleetCostHeadlineWithoutQuota(u)
	}
	if u == nil || len(u.Fleet) == 0 {
		return p
	}
	if !u.HeldSince.IsZero() {
		p.Notes = append(p.Notes, "Figures from the last complete read at "+u.HeldSince.Local().Format("15:04")+"; no newer complete read.")
	}
	p.HasUsage = true
	longest := u.Fleet[len(u.Fleet)-1]
	p.Window = clean(windowName(longest.Window))
	accounts := faceAccounts(u.Accounts)
	partial := slices.ContainsFunc(u.Fleet, func(w Usage) bool { return w.Partial })
	p.Prices = pricesSentence(u.PricesAsOf, now)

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
			names = append(names, pageHarnessLabel(a.Harness))
		}
		note := "this snapshot did not read every session file"
		if len(names) > 0 {
			note = "this snapshot did not read every " + strings.Join(names, ", ") + " session file"
		}
		p.Notes = append(p.Notes, "Lower bounds: "+note+". Figures marked “or more” count only the files it read.")
	}
	if n := listPriceUsage(longest).Unpriced; n > 0 && len(p.Kinds) == 0 {
		p.Notes = append(p.Notes, si(n)+" tokens of a model with no price are not counted.")
	}

	var models []Usage
	var modelKinds []usage.AccountKind
	for _, mu := range trailingModels(u) {
		w, ok := windowOf(mu.Usage, longest.Window)
		if !ok {
			continue
		}
		row := pageCostRow{Name: clean(modelName(mu.Model)), Harness: pageHarnessLabel(mu.Harness), Fresh: si(w.Fresh), Cached: si(w.CacheRead), Output: si(w.Out)}
		if mu.kind != "" || splitsUsageKinds(u) {
			// With one billing kind in the fleet the rows do not repeat it:
			// the card above the tables says it once.
			if len(u.FleetByKind) != 1 {
				row.Harness += " · " + kindPhrase(mu.kind)
			}
			switch mu.kind {
			case usage.KindMetered:
				row.OrMore = w.Partial && w.CostUSD != nil
				row.Cost, row.CostNotes = pageCostCell(mu.kind, w, false, row.OrMore)
			case usage.KindInternal:
				// The Tokens column of the row holds what an internal model used.
			case "":
				row.Cost = "cost by kind unavailable"
			default:
				row.Cost, row.CostNotes = pageCostCell(mu.kind, w, false, costOrMore(costFaceUsage(mu.kind, w)) != "")
			}
		} else {
			row.OrMore = w.Partial && w.CostUSD != nil && !hasRecordedCost(w)
			row.Cost, row.CostNotes = pageCostCell(usage.KindUnknown, w, false, row.OrMore)
		}
		if usedNothing(w) {
			// A model with no use in the window has no token line.
			row.Fresh, row.Cached, row.Output = "", "", ""
			if row.Cost == "" {
				row.Cost = pageNoUse
			}
		}
		models = append(models, w)
		modelKinds = append(modelKinds, mu.kind)
		p.Models = append(p.Models, row)
	}
	if splitsUsageKinds(u) {
		setKindShares(p.Models, models, modelKinds)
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
				s = &seat{key: key, kind: a.Kind, account: accountPageName(a, accounts)}
				index[indexKey] = s
				seats = append(seats, s)
			}
			if h := pageHarnessLabel(a.Harness); !containsString(s.harnesses, h) {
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
	// unsplit says a row holds cache writes with no lifetime in its record.
	unsplit := false
	cacheWrites := func(row *pageCostRow, w Usage, kind usage.AccountKind) {
		var none bool
		row.CacheWrites, row.CacheNotes, none = pageCacheWrites(w, kind)
		unsplit = unsplit || none
	}
	for _, s := range seats {
		w, _ := windowOf(s.usage, longest.Window)
		meta := clean(s.key.Session) + " · " + strings.Join(s.harnesses, ", ")
		if splitsUsageKinds(u) {
			meta += " · " + kindPhrase(s.kind) + " · " + s.account
		}
		row := pageCostRow{Name: clean(s.key.Handle), Meta: meta, OrMore: w.Partial && w.CostUSD != nil && (!usesListPrice(s.kind) || !hasRecordedCost(w))}
		cacheWrites(&row, w, s.kind)
		// An internal account has tokens and no price. Its row names the
		// billing kind once, in the line under the agent.
		tokens := s.kind == usage.KindInternal && splitsUsageKinds(u)
		if tokens {
			row.Cost = pageTokens(w)
			row.OrMore = false
		} else {
			row.Cost, row.CostNotes = pageCostCell(s.kind, w, true, row.OrMore)
		}
		if w5, ok := windowOf(s.usage, usage.Window5h); ok {
			if tokens {
				row.Cost5h = pageTokens(w5)
			} else {
				row.OrMore5h = w5.Partial && w5.CostUSD != nil && (!usesListPrice(s.kind) || !hasRecordedCost(w5))
				row.Cost5h, row.Cost5hNotes = pageCostCell(s.kind, w5, true, row.OrMore5h)
			}
			if !w5.LastAt.IsZero() && w5.LastContextTokens > 0 {
				row.Context, row.ContextAge = si(w5.LastContextTokens), age(now.Sub(w5.LastAt))+" ago"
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
		row := pageCostRow{Name: "Other sessions", Meta: pageHarnessLabel(a.Harness) + " · " + pluralize(a.OtherSessions, "session"), Other: true}
		cacheWrites(&row, w, a.Kind)
		if splitsUsageKinds(u) {
			row.Meta += " · " + kindPhrase(a.Kind) + " · " + accountPageName(a, accounts)
		}
		if a.Unattributed {
			row.Name = a.Provider + " unattributed sessions"
		}
		w5, has5h := windowOf(a.Other, usage.Window5h)
		if a.Kind == usage.KindInternal {
			row.Cost = pageTokens(w)
			row.Cost5h = "tokens only"
			if has5h {
				row.Cost5h = pageTokens(w5)
			}
		} else {
			row.OrMore = w.Partial && w.CostUSD != nil && (!usesListPrice(a.Kind) || !hasRecordedCost(w))
			row.Cost, row.CostNotes = pageCostCell(a.Kind, w, true, row.OrMore)
			if has5h {
				row.OrMore5h = w5.Partial && w5.CostUSD != nil && (!usesListPrice(a.Kind) || !hasRecordedCost(w5))
				row.Cost5h, row.Cost5hNotes = pageCostCell(a.Kind, w5, true, row.OrMore5h)
				row.CacheShare, _ = cacheReadShare(w5)
			}
		}
		p.Seats = append(p.Seats, row)
		seatUsage = append(seatUsage, w)
		rowKinds = append(rowKinds, a.Kind)
	}
	if splitsUsageKinds(u) {
		setKindShares(p.Seats, seatUsage, rowKinds)
	} else {
		setShares(p.Seats, seatUsage)
	}
	p.SeatsEmpty = "No spend is recorded for an agent in this snapshot."
	if unsplit {
		p.About = append(p.About, "Where no split is shown, the program did not record how long the cache is kept.")
	}

	buildTurnsTable(&p, u, pageHarnessLabel)
	// The page says what "or more" means in the turns table; the sentence
	// about files not read belongs to the figures above it.
	if slices.ContainsFunc(p.Turns, pageTurnRow.Bound) || p.TurnsTotal != nil && p.TurnsTotal.Bound() {
		p.TurnsNote += " In this table, \u201cor more\u201d means that the cost does not count tokens with no price, a session that was not measured, or prompts over the session limit."
	}
	return p
}

// accountPageName names an account on a page without a path or a raw key:
// its label, or its provider's name. Another account of the same provider
// adds the home folder's name or the short account id, to tell them apart.
func accountPageName(a AccountUsage, accounts []AccountUsage) string {
	if a.Label != "" {
		return accountDisplayName(a)
	}
	provider := accountProvider(a)
	name := providerLabel(provider)
	for _, other := range accounts {
		if other.Key == a.Key || other.Label != "" || accountProvider(other) != provider || other.Unattributed != a.Unattributed {
			continue
		}
		if tell := accountTell(a); tell != "" {
			name += " " + tell
		}
		break
	}
	if a.Unattributed {
		name += " · unattributed"
	}
	return clean(name)
}

// homeName is a home folder's name without its leading dots: "~/.claude-work"
// is "claude-work"; a root has none.
func homeName(home string) string {
	if base := strings.TrimLeft(filepath.Base(filepath.Clean(home)), "."); base != "/" {
		return base
	}
	return ""
}

// accountTell is what tells an account apart from another of its provider:
// "· <home folder name>" for an account keyed by its home, "#<id>" for one
// keyed by a short account id.
func accountTell(a AccountUsage) string {
	home, byHome := accountHome(a)
	if byHome {
		// A home outside the user's folder has an opaque public alias
		// ("container:…"), which is no name to show.
		if base := homeName(home); base != "" && !strings.HasPrefix(home, "container:") {
			return "· " + base
		}
		return ""
	}
	if home != "" {
		return "#" + home[:min(len(home), 8)]
	}
	return ""
}

// accountHome returns the home folder an account key names, as
// accountDisplayName reads it, or the key's account id when the key names
// no folder.
func accountHome(a AccountUsage) (string, bool) {
	key := strings.TrimSuffix(a.Key, "#unattributed")
	if _, home, byHome := strings.Cut(key, "@"); byHome {
		return home, true
	}
	_, id, _ := strings.Cut(key, ":")
	return id, strings.ContainsAny(id, "/~")
}

// vendorNames are the page names of the provider keys that name a vendor
// (usage.ProviderForHarness); every other provider key is a harness key.
var vendorNames = map[string]string{"anthropic": "Anthropic", "openai": "OpenAI", "openrouter": "OpenRouter"}

// providerLabel names a provider on a page: a vendor by its name, a
// harness as HarnessLabel names it, never a lowercase key.
func providerLabel(provider string) string {
	if name, ok := vendorNames[provider]; ok {
		return name
	}
	if name := pageHarnessLabel(provider); name != "" {
		return sentenceCase(name)
	}
	return ""
}

// pageBucket names a limit's bucket on a page: a bucket led by its harness
// key ("claude", "claude_opus") is led by the harness's name instead.
func pageBucket(bucket, harness string) string {
	first, _, _ := strings.Cut(bucket, " ")
	if end := strings.IndexAny(first, "-_/"); end >= 0 {
		first = first[:end]
	}
	if name := pageHarnessLabel(harness); first != "" && strings.EqualFold(first, harness) {
		return name + bucket[len(first):]
	}
	return bucket
}

// accountPageState says on a page what the board read about an account:
// that it is the login signed in now in a home of its program, and when its
// limits were last read. An account that is not that login gets no word,
// because the board cannot tell a replaced login from one it never read.
func accountPageState(a AccountUsage, now time.Time) string {
	if a.Unattributed {
		return ""
	}
	var state []string
	if activeAccount(a) {
		state = append(state, "signed in now")
	}
	if read := limitsReadAgo(a, now); read != "" {
		state = append(state, read)
	}
	return strings.Join(state, ", ")
}

// pageUnknownLimit says why a limit is unknown in plain words. The
// collectors' reasons (publicSavedLimitReason lists them) stay in the text
// and JSON faces.
func pageUnknownLimit(reason, harness string) string {
	name := pageHarnessLabel(harness)
	if name == "" {
		name = "This program"
	}
	switch {
	case strings.Contains(reason, "status line relay off"):
		if harness == usage.Claude {
			return claudeNoWindowNumbers
		}
		return name + " does not send its plan use to the board yet."
	case strings.Contains(reason, "records no plan limits"):
		return name + " does not report plan limits."
	case reason == usage.SessionFormatUnknown, strings.Contains(reason, "this version does not read them"):
		return "This " + name + " version is not supported yet, so its limits are not known."
	case strings.HasPrefix(reason, "plan facts not read ("), strings.HasPrefix(reason, "last app-server read failed ("):
		return name + " plan limits could not be read."
	case strings.HasPrefix(reason, "credit balance not reported"):
		return "Credit balance not reported."
	case strings.HasPrefix(reason, "spend cap not reported"):
		return "Spend cap not reported."
	case strings.Contains(reason, "windows not reported"):
		if harness == usage.Claude {
			return claudeNoWindowNumbers
		}
		return name + " did not report its 5 h and weekly limits."
	}
	return name + " has not reported its plan limits yet."
}

func accountLimitPages(u *UsageView, now time.Time) []pageCostLimit {
	if u == nil {
		return nil
	}
	var limits []pageCostLimit
	for _, a := range orderedAccounts(u.Accounts) {
		pl := pageCostLimit{
			Account: accountPageName(a, u.Accounts),
			State:   accountPageState(a, now),
			Plan:    clean(a.Plan),
		}
		if a.Unattributed {
			pl.Lines = append(pl.Lines, pageLimitLine{Text: unmarkedSessions})
		} else {
			// A Claude account with no status line reading says so once.
			noReading := ""
			if a.Harness == usage.Claude {
				noReading = usage.ClaudeRelayOff
			}
			if len(a.Limits) == 0 {
				pl.Lines = append(pl.Lines, pageLimitLine{Text: pageUnknownLimit(noReading, a.Harness)})
			}
			for _, l := range a.Limits {
				var text string
				if l.Kind == "unknown" && l.Since.IsZero() {
					text = pageUnknownLimit(l.Reason, a.Harness)
				} else {
					text = clean(limitSentence(l, pageBucket(l.Bucket, a.Harness), a.Harness, now))
					if l.Source == appServer && l.Status == string(facts.StatusStale) {
						text += " · stale"
					}
				}
				line := pageLimitLine{Text: text, Reached: reachedLimitInForce(l, now)}
				if (l.Kind == "window" || l.Kind == "cap" || l.Kind == "credits") && capFresh(&l, now) {
					line.Remaining = remainingQuota(&l)
				}
				// The meter draws what is left; the line names that figure once.
				if r := line.Remaining; r != nil && !strings.Contains(line.Text, r.Label()) {
					line.Text += " · " + r.Label()
				}
				pl.Lines = append(pl.Lines, line)
			}
			if a.Harness == usage.Claude && len(a.Limits) > 0 && !hasClaudeStatusline(a.Limits) {
				pl.Lines = append(pl.Lines, pageLimitLine{Text: pageUnknownLimit(noReading, a.Harness)})
			}
		}
		if a.Kind == usage.KindInternal {
			// The line has no column: each window carries its name.
			parts := []string{"Internal tokens"}
			for _, w := range accountUsage(a) {
				parts = append(parts, w.Label+": "+pageTokens(w))
			}
			pl.Lines = append(pl.Lines, pageLimitLine{Text: strings.Join(parts, " · ")})
		} else if l := accountCostFigure(a); l != "" {
			pl.Lines = append(pl.Lines, pageLimitLine{Text: l})
		}
		if !a.Unattributed && a.Kind == usage.KindUnknown {
			pl.KindKey = "usage.accounts[" + clean(a.Key) + "]"
		}
		limits = append(limits, pl)
	}
	return limits
}

// KindUnset lists the accounts whose billing kind the owner can declare.
func (p pageCost) KindUnset() (unset []pageCostLimit) {
	for _, l := range p.Limits {
		if l.KindKey != "" {
			unset = append(unset, l)
		}
	}
	return unset
}

func hasRemaining(l pageCostLimit) bool {
	return slices.ContainsFunc(l.Lines, func(line pageLimitLine) bool { return line.Remaining != nil || line.Reached })
}

// setShares gives each priced row its part of the rows' priced total, as a
// percent with one decimal; a priced row of a zero total has 0.0%. Only an
// unpriced row has no share.
func setShares(rows []pageCostRow, us []Usage) {
	us = append([]Usage(nil), us...)
	for i := range us {
		us[i] = listPriceUsage(us[i])
	}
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
		parts = append(parts, windowName(u.Window)+" "+windowTokenCounts(u))
	}
	return strings.Join(parts, " · ")
}

func windowTokenCounts(u Usage) string {
	return si(u.Fresh) + " fresh, " + si(u.CacheRead) + " cached, " + si(u.Out) + " output"
}

func fleetWindowFigures(us []Usage, explicitListPrice bool) string {
	var parts []string
	for _, u := range us {
		if explicitListPrice {
			u = listPriceUsage(u)
		}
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

// HarnessLabel names a harness as the terminal Floor does, or by its key
// when the Floor prints no label for it. The team new preview uses it too.
func HarnessLabel(h string) string {
	if name := harnessName(h); name != "" {
		return clean(name)
	}
	return clean(h)
}

// pageHarnessLabel is HarnessLabel in a page's words.
func pageHarnessLabel(h string) string {
	if name, ok := providerNames[h]; ok {
		return name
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
				u[k].ListPriceUSD, u[k].ListPriceKind = nil, ""
				u[k].CacheWrite5mListPriceUSD, u[k].CacheWrite1hListPriceUSD = nil, nil
			}
			a.Workers[j].Usage = u
		}
		a.Other = append([]Usage(nil), a.Other...)
		for k := range a.Other {
			a.Other[k].CostUSD, a.Other[k].CostKind = nil, ""
			a.Other[k].ListPriceUSD, a.Other[k].ListPriceKind = nil, ""
			a.Other[k].CacheWrite5mListPriceUSD, a.Other[k].CacheWrite1hListPriceUSD = nil, nil
		}
	}
	return out
}

// fleetKindRows uses the published order and keeps each figure in its own billing kind.
func fleetKindRows(kinds []FleetKind) []pageCostKind {
	var rows []pageCostKind
	for _, k := range kinds {
		var row pageCostKind
		var notes []string
		switch k.Kind {
		case usage.KindSubscription:
			row.Label = "Subscription"
			notes = append(notes, "Estimated list-price equivalent · not billed")
		case usage.KindMetered:
			row.Label = "Metered"
		case usage.KindInternal:
			row.Label = "Internal"
		case usage.KindUnknown:
			row.Label = "Unknown"
			notes = append(notes, "Billing kind unknown · estimated list-price equivalent")
		default:
			continue
		}
		for _, id := range []string{usage.Window5h, usage.Window7d} {
			window, ok := windowOf(k.Usage, id)
			cell := pageKindWindow{Figure: "—"}
			if ok {
				idle := usedNothing(window)
				if usesListPrice(k.Kind) {
					window = listPriceUsage(window)
				}
				switch {
				case idle:
					cell.Figure = pageNoUse
				case k.Kind == usage.KindInternal:
					cell.Figure = pageTokens(window)
				default:
					if k.Kind == usage.KindUnknown {
						cell.Tokens = windowTokenCounts(window)
					}
					// Name unpriced tokens below their own windows. Preserve "no price"
					// when the unpriced count is the only evidence of usage.
					if window.Unpriced > 0 {
						notes = append(notes, windowName(id)+" · "+si(window.Unpriced)+" tokens unpriced")
						if window.CostUSD != nil {
							window.Unpriced = 0
						}
					}
					cell.Figure = strings.TrimSpace(costFigure(window)) + costOrMore(window)
				}
			}
			row.Windows = append(row.Windows, cell)
		}
		row.Note = strings.Join(notes, " · ")
		rows = append(rows, row)
	}
	return rows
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
		return ""
	}
	if splitsUsageKinds(u) {
		var parts []string
		for _, row := range u.FleetByKind {
			switch row.Kind {
			case usage.KindSubscription:
				parts = append(parts, "Subscription limits below; estimated list-price equivalent · not billed: "+fleetWindowFigures(row.Usage, true))
			case usage.KindMetered:
				parts = append(parts, "Metered: "+fleetWindowFigures(row.Usage, false))
			case usage.KindInternal:
				parts = append(parts, "Internal: "+tokensOnly(row.Usage)+" tokens only")
			case usage.KindUnknown:
				parts = append(parts, "Unknown: "+tokensOnly(row.Usage)+" tokens; estimate "+fleetWindowFigures(row.Usage, true))
			}
		}
		partsText := strings.Join(parts, ". ")
		return partsText + "."
	}
	var figures []string
	priced, partial := false, false
	for _, w := range u.Fleet {
		w = listPriceUsage(w)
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

// costViewUsage selects the existing board window without changing the
// source facts. Five-hour selection omits the seven-day prompt-turn data.
// An empty window retains the legacy view, which predates the shared control.
func costViewUsage(u *UsageView, window string) (*UsageView, string) {
	if u == nil || window == "" {
		return u, ""
	}
	selected := *u
	switch window {
	case "5h", "7d":
		selected.Fleet = []Usage{}
		for _, row := range u.Fleet {
			if row.Window == window {
				selected.Fleet = append(selected.Fleet, row)
			}
		}
		selected.FleetByKind = make([]FleetKind, 0, len(u.FleetByKind))
		for _, group := range u.FleetByKind {
			row := FleetKind{Kind: group.Kind, Models: group.Models}
			for _, usage := range group.Usage {
				if usage.Window == window {
					row.Usage = append(row.Usage, usage)
				}
			}
			if len(row.Usage) > 0 {
				selected.FleetByKind = append(selected.FleetByKind, row)
			}
		}
		if window == "5h" {
			selected.SeatTurns, selected.TurnCoverage = nil, nil
		}
		return &selected, ""
	case "30d", "all":
		selected.Fleet, selected.FleetByKind = nil, nil
		selected.SeatTurns, selected.TurnCoverage = nil, nil
		label := "All"
		if window == "30d" {
			label = "30 d"
		}
		return &selected, "The board has no " + label + " usage window. Its plan limits are shown below."
	default:
		return costViewUsage(u, defaultHistoryWindow)
	}
}

// buildTurnsTable writes the turns table: per seat, the turns a mail alert
// started, their cost, their share of the seat's cost, the median cost of
// one, and the turns the person started. A seat with usage rows and no
// prompt events is named in the note, never shown as a zero.
func turnSeatTotals(u *UsageView) map[string]float64 {
	// A seat's total cost for the share: the seat rows of the by-seat
	// table, keyed by kind and exact seat identity.
	totals := map[string]float64{}
	for _, a := range faceAccounts(u.Accounts) {
		for _, wk := range a.Workers {
			w, ok := windowOf(wk.Usage, longestWindow(u))
			if !ok {
				continue
			}
			kind := a.Kind
			if kind == "" {
				kind = usage.KindUnknown
			}
			if kind != usage.KindMetered {
				w = listPriceUsage(w)
			}
			k := string(kind) + "\x00" + wk.Session + "\x00" + wk.Handle
			totals[k] += dollarsOf(w)
		}
	}
	return totals
}

func buildTurnRow(u *UsageView, st SeatTurns, totals map[string]float64) pageTurnRow {
	kind, money := turnMoney(u, st)
	if kind == "" {
		kind = usage.KindUnknown
	}
	doorbell, owner, median := st.DoorbellCost, st.OwnerCost, st.DoorbellMedian
	unpriced := st.DoorbellUnpriced + st.OwnerUnpriced
	if money {
		doorbell, owner, median, unpriced = turnValues(st, kind)
	}
	row := pageTurnRow{Name: clean(st.Handle), Meta: clean(st.Session)}
	row.Turns = strconv.Itoa(st.DoorbellTurns)
	row.Cost = costOrNone(doorbell)
	// A figure is a lower bound when a turn had no priced response
	// or a session of the seat was not measured.
	row.OrMore = (st.DoorbellTurns > 0 && doorbell == nil) || st.Unmeasured > 0 || st.TruncatedPrompts > 0 || unpriced > 0
	k := string(kind) + "\x00" + st.Session + "\x00" + st.Handle
	if unpriced == 0 && st.Unmeasured == 0 && st.TruncatedPrompts == 0 && doorbell != nil && totals[k] > 0 {
		row.Share = shareWords(100 * *doorbell / totals[k])
	}
	if median != nil && st.TruncatedPrompts == 0 {
		row.Median = dollars(*median)
	}
	row.Owner = strconv.Itoa(st.OwnerTurns)
	if !money {
		row.Cost, row.Share, row.Median = "—", "", "—"
		if kinds := seatKinds(u, st); len(kinds) == 1 && kinds[0] == usage.KindInternal {
			row.Cost = workerTokens(st, u.Accounts)
		}
	} else {
		if kind == usage.KindSubscription && row.Cost != "none" {
			row.Cost = "estimate · " + row.Cost
		}
		if unpriced > 0 || st.Unmeasured > 0 || st.TruncatedPrompts > 0 {
			if row.Cost != "none" {
				row.Cost += " (lower bound)"
			}
		}
		if owner != nil {
			row.Owner += " · " + dollars(*owner)
			if kind == usage.KindSubscription {
				row.Owner += " (estimate)"
			}
			if unpriced > 0 || st.Unmeasured > 0 || st.TruncatedPrompts > 0 {
				row.Owner += " (lower bound)"
			}
		}
	}
	return row
}

// buildTurnsTable names harnesses in its note with harness: the page uses
// its own words, and the status JSON and text keep the released names.
func buildTurnsTable(p *pageCost, u *UsageView, harness func(string) string) {
	if len(u.Fleet) == 0 || len(u.SeatTurns) == 0 && len(u.TurnCoverage) == 0 {
		return
	}
	p.TurnsEmpty = "No agent has prompt records in this snapshot."
	totals := turnSeatTotals(u)
	for _, st := range u.SeatTurns {
		p.Turns = append(p.Turns, buildTurnRow(u, st, totals))
	}
	// The totals row: the sum over the seat rows, marked "or more" when
	// any seat's figure is a lower bound.
	if len(p.Turns) > 0 {
		turns, owner := 0, 0
		for _, st := range u.SeatTurns {
			turns += st.DoorbellTurns
			owner += st.OwnerTurns
		}
		figures, withheld := turnFigures(u)
		if turns > 0 {
			tot := &pageTurnTotal{Turns: strconv.Itoa(turns), Owner: strconv.Itoa(owner),
				Cost: turnFiguresText(figures, withheld)}
			if !splitsUsageKinds(u) {
				for _, amount := range figures {
					tot.OrMore = tot.OrMore || amount.partial
				}
			}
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
			names = append(names, harness(h))
		}
		note = append(note, "Not measured: sessions of no listed seat whose records hold no prompt rows ("+strings.Join(names, ", ")+").")
	}
	for _, st := range u.SeatTurns {
		if st.TruncatedPrompts > 0 {
			note = append(note, fmt.Sprintf("Turn costs and counts for %s are lower bounds; shares and medians are omitted for the retained sample: %d prompts over the %d-prompt session cap.", st.Handle, st.TruncatedPrompts, usage.TurnPromptLimit))
		}
	}
	p.TurnsNote = strings.Join(note, " ")
	if u.Fleet[len(u.Fleet)-1].Partial {
		p.TurnsPartial = "Figures marked \u201cor more\u201d count only the files this snapshot read."
	}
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
