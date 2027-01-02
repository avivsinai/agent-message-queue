package board

import (
	"maps"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	facts "github.com/avivsinai/agent-message-queue/usage"
)

// Usage is what was spent in one window: per worker, per account's other
// sessions, or the whole fleet. Fresh is uncached input plus cache writes
// plus output; cache reads are shown beside it, never summed into it.
type Usage struct {
	Window     string    `json:"window"`
	WindowFrom time.Time `json:"window_from"`
	// WindowTo is the read clock that measured the sum. Stored with it;
	// a projection at read time changes no window field. Zeroed in the
	// facts digest together with WindowFrom so an unchanged pass stays
	// quiet.
	WindowTo   time.Time `json:"window_to,omitzero"`
	Label      string    `json:"label"`
	In         int64     `json:"input"`
	CacheRead  int64     `json:"cache_read"`
	CacheWrite int64     `json:"cache_write"`
	// CacheWrite5m, CacheWrite1h, and CacheWriteUnknownTTL partition
	// CacheWrite by recorded cache lifetime while keeping CacheWrite as
	// the full total.
	CacheWrite5m             int64    `json:"cache_write_5m,omitempty"`
	CacheWrite1h             int64    `json:"cache_write_1h,omitempty"`
	CacheWriteUnknownTTL     int64    `json:"cache_write_unknown_ttl,omitempty"`
	CacheWrite5mListPriceUSD *float64 `json:"cache_write_5m_list_price_usd,omitempty"`
	CacheWrite1hListPriceUSD *float64 `json:"cache_write_1h_list_price_usd,omitempty"`
	CacheWrite5mUnpriced     int64    `json:"cache_write_5m_unpriced_tokens,omitempty"`
	CacheWrite1hUnpriced     int64    `json:"cache_write_1h_unpriced_tokens,omitempty"`
	Out                      int64    `json:"output"`
	Fresh                    int64    `json:"fresh"`
	// CostUSD preserves the harness-supplied amount and kind when present,
	// or the established table-derived amount otherwise.
	CostUSD  *float64 `json:"cost_usd,omitempty"`
	CostKind string   `json:"cost_kind,omitempty"`
	// ListPriceUSD is always the independent table-derived comparison figure.
	ListPriceUSD  *float64 `json:"list_price_usd,omitempty"`
	ListPriceKind string   `json:"list_price_kind,omitempty"`
	// Unpriced retains the native unresolved-cost meaning. The separate
	// list-price count also includes recorded events with no table row.
	Unpriced          int64     `json:"unpriced_tokens,omitzero"`
	ListPriceUnpriced int64     `json:"list_price_unpriced_tokens,omitempty"`
	AsOf              time.Time `json:"as_of,omitzero"`
	// Partial means some session files were not read: the figures are
	// "at least".
	Partial bool `json:"partial"`
	// Unknown says why the spend is unknown when every session behind it
	// has records of an unverified version; the figures are then not a
	// measurement, not even a lower bound.
	Unknown string `json:"unknown,omitempty"`
	// LastContextTokens is the newest counted response's prompt size: its
	// input, cache reads and cache writes, with LastAt its time. It is one
	// response, never a window sum.
	LastContextTokens int64     `json:"last_context_tokens,omitzero"`
	LastAt            time.Time `json:"last_at,omitzero"`
}

// UsageView is the usage part of the board: the fleet total and, per
// harness account, its limits, its mapped workers and its other sessions in
// this project.
type UsageView struct {
	// modelObservations stays out of the public model. The acquisition moves
	// it to the internal Snapshot before this view is serialized.
	modelObservations []usage.ModelObservation
	// modelUses stays out of it in the same way.
	modelUses usage.ModelUses
	// ModelStops are current Pi transcript facts for ready conversations.
	// A final error or affirmative final completion is concrete evidence.
	ModelStops map[string]usage.PiModelStop `json:"model_stops,omitempty"`
	Fleet      []Usage                      `json:"fleet"`
	Accounts   []AccountUsage               `json:"accounts"`
	// FleetByKind splits Fleet by account kind over the same trailing
	// windows; the rows of all kinds sum to Fleet. An account with no
	// kind counts as unknown.
	FleetByKind []FleetKind `json:"fleet_by_kind,omitempty"`
	// SeatTurns holds, largest doorbell cost first, the seats whose
	// sessions have prompt events, for the 7 d window.
	SeatTurns []SeatTurns `json:"seat_turns,omitempty"`
	// TurnCoverage says what the seat-turn figures do not cover: the
	// harnesses whose readers read no prompts for a seat that has usage
	// rows, and nothing else. Empty when every measured seat is covered.
	TurnCoverage []string `json:"turn_coverage,omitempty"`
	// FleetModels is the fleet's spend per harness and model over the
	// trailing windows.
	FleetModels []ModelUsage `json:"fleet_models"`
	// PricesAsOf dates the price table behind every list-price figure.
	PricesAsOf string `json:"prices_as_of,omitempty"`
	// HeldSince is set while the published spend is from an earlier
	// complete read, and is the time that read was last confirmed. A read
	// that was less complete holds it for at most LimitsStaleAfter; a
	// watch whose reads fail or are late holds it until the next one.
	HeldSince time.Time `json:"held_since,omitzero"`
	// NotReadWhy is the plain reason why the view has no figures. It is set
	// while the watch has had no usage read that ended well.
	NotReadWhy string `json:"not_read_why,omitempty"`
	// ListedIDs holds, per harness, the native session ids of the session
	// files the read listed in its homes, whether or not any rows came
	// back from them. Reason (a) compares a seat's ready record against
	// this list; nil means the read ran but listed nothing.
	ListedIDs map[string][]string `json:"listed_ids,omitempty"`
}

// SeatTurns is what one seat's turns spent, for the 7 d window: the turns
// a mail alert started and their cost, the turns the person started and
// their cost, and the median cost of one alert turn. PromptsSince is the
// oldest prompt the reader has for the seat inside the window, so a face
// can say what the figures cover. A seat's figures cover only the sessions
// whose records hold prompt rows; when another session of the seat spent
// without prompt rows, TurnCoverage names its harness once.
type SeatTurns struct {
	Session string `json:"session"`
	Handle  string `json:"handle"`
	// DoorbellTurns, OwnerTurns are the counts.
	DoorbellTurns int `json:"doorbell_turns"`
	OwnerTurns    int `json:"owner_turns"`
	// DoorbellCost, OwnerCost are the classes' costs in US dollars.
	DoorbellCost *float64 `json:"doorbell_cost,omitempty"`
	OwnerCost    *float64 `json:"owner_cost,omitempty"`
	// DoorbellMedian is the median cost of one doorbell turn, over the
	// turns whose responses have a price.
	DoorbellMedian *float64 `json:"doorbell_median_cost,omitempty"`
	// These additive fields carry the public comparison. The fields above
	// retain their original native-cost meanings.
	DoorbellListPriceCost   *float64 `json:"doorbell_list_price_cost,omitempty"`
	OwnerListPriceCost      *float64 `json:"owner_list_price_cost,omitempty"`
	DoorbellListPriceMedian *float64 `json:"doorbell_list_price_median_cost,omitempty"`
	// PromptsSince is the oldest prompt read for the seat in the window.
	PromptsSince time.Time `json:"prompts_since,omitzero"`
	// UnmeasuredSessions is how many of the seat's sessions spent but
	// read no prompt rows: the figures are lower bounds while it is
	// above zero, as every partial figure of the Cost view is.
	Unmeasured int `json:"unmeasured_sessions,omitempty"`
	// UnmeasuredHarness names the harness of an unmeasured session, for
	// the coverage note when no seat can carry it.
	UnmeasuredHarness string `json:"unmeasured_harness,omitempty"`
	TruncatedPrompts  int    `json:"truncated_prompts,omitempty"`
	// DoorbellUnpriced and OwnerUnpriced retain native unresolved-cost counts.
	DoorbellUnpriced int64 `json:"doorbell_unpriced_tokens,omitzero"`
	OwnerUnpriced    int64 `json:"owner_unpriced_tokens,omitzero"`
	// The list-price counts qualify public turn figures and their shares.
	DoorbellListPriceUnpriced int64 `json:"doorbell_list_price_unpriced_tokens,omitempty"`
	OwnerListPriceUnpriced    int64 `json:"owner_list_price_unpriced_tokens,omitempty"`
}

// listPriceUnpriced keeps pre-list-price snapshots compatible. In current
// data, public unpriced tokens are a superset of native unpriced tokens.
func (st SeatTurns) listPriceUnpriced() int64 {
	doorbell, owner := st.DoorbellListPriceUnpriced, st.OwnerListPriceUnpriced
	if doorbell == 0 {
		doorbell = st.DoorbellUnpriced
	}
	if owner == 0 {
		owner = st.OwnerUnpriced
	}
	return doorbell + owner
}

// ModelUsage is the spend of one model in each window. Model "" is the
// spend whose record names no model.
type ModelUsage struct {
	Model   string  `json:"model"`
	Harness string  `json:"harness"`
	Usage   []Usage `json:"usage"`
}

// AccountUsage is one harness account. Limits are account facts and never
// appear on a worker.
type AccountUsage struct {
	Key     string        `json:"key"`
	Harness string        `json:"harness"`
	Limits  []usage.Limit `json:"limits"`
	Workers []WorkerUsage `json:"workers"`
	// Other is the spend of eligible sessions no structural record maps to
	// a worker.
	Other         []Usage `json:"other"`
	OtherSessions int     `json:"other_sessions"`
	// Models is the account's spend per model, largest 7 d cost first.
	Models  []ModelUsage `json:"models"`
	Partial bool         `json:"partial"`
	Detail  string       `json:"detail,omitempty"`
	// Kind, KindSource, Plan, RemoteKey describe which login this account is:
	// its rate plan category, where the kind was decided, the reported plan
	// label and the hashed remote account id. Carried, never computed here.
	Kind       usage.AccountKind `json:"kind,omitempty"`
	KindSource usage.KindSource  `json:"kind_source,omitempty"`
	Plan       string            `json:"plan,omitempty"`
	RemoteKey  string            `json:"remote_key,omitempty"`
	// Provider, Label, Active, ActiveHomes, Unattributed are the account's
	// identity carriers for the face slice: which provider brand the account
	// belongs to, the home-or-plan label a multi-account reader can show,
	// whether the account is active, which homes are active for it, and the
	// flag that spends outside any identifiable login fell here.
	Provider     string   `json:"provider,omitempty"`
	Label        string   `json:"label,omitempty"`
	Active       bool     `json:"active,omitempty"`
	ActiveHomes  []string `json:"active_homes,omitempty"`
	Unattributed bool     `json:"unattributed,omitempty"`
	// ListedIDs holds the native session ids of the session files the read
	// listed in this account's homes, whether or not rows came back from
	// them; the Floor's not-measured reason (a) reads it.
	ListedIDs []string `json:"listed_ids,omitempty"`
	// Unlisted marks a listing that could not name every session file: an
	// id absent from ListedIDs may still be among the files the read
	// missed. It is reason (a)'s hedge.
	Unlisted bool `json:"unlisted,omitempty"`
	// Listed marks that the read listed this account's homes, even when it
	// listed no file: an empty listing is a fact, an absent field means a
	// snapshot written before listings were carried.
	Listed bool `json:"listed,omitempty"`
}

// WorkerUsage is one worker's spend on one account. Sessions are private
// snapshot facts, never native identifiers in a public JSON face.
type WorkerUsage struct {
	Session  string   `json:"session"`
	Handle   string   `json:"handle"`
	Usage    []Usage  `json:"usage"`
	Sessions []string `json:"harness_sessions,omitempty"`
	// Models sums exact per-seat model ids over the trailing windows.
	Models []ModelUsage `json:"models,omitempty"`
}

// Public usage types are allow-listed. The private snapshot retains native
// session IDs, transcript paths and model stops for evidence and retry; none
// belongs on the owner's JSON faces. A new field needs an explicit public
// projection instead of becoming public by default.
func publicUsage(row Usage) Usage {
	w5m, w1h, wUnk := cacheWriteBreakdown(row)
	return Usage{
		Window: row.Window, WindowFrom: row.WindowFrom, WindowTo: row.WindowTo,
		Label: row.Label, In: row.In, CacheRead: row.CacheRead, CacheWrite: row.CacheWrite,
		CacheWrite5m: w5m, CacheWrite1h: w1h, CacheWriteUnknownTTL: wUnk,
		CacheWrite5mListPriceUSD: row.CacheWrite5mListPriceUSD, CacheWrite1hListPriceUSD: row.CacheWrite1hListPriceUSD,
		CacheWrite5mUnpriced: row.CacheWrite5mUnpriced, CacheWrite1hUnpriced: row.CacheWrite1hUnpriced,
		Out: row.Out, Fresh: row.Fresh, CostUSD: row.CostUSD, CostKind: row.CostKind,
		ListPriceUSD: row.ListPriceUSD, ListPriceKind: row.ListPriceKind,
		Unpriced: row.Unpriced, ListPriceUnpriced: row.ListPriceUnpriced,
		AsOf: row.AsOf, Partial: row.Partial, Unknown: row.Unknown,
		LastContextTokens: row.LastContextTokens, LastAt: row.LastAt,
	}
}

func publicUsages(rows []Usage) []Usage {
	if rows == nil {
		return nil
	}
	out := make([]Usage, len(rows))
	for i, row := range rows {
		out[i] = publicUsage(row)
	}
	return out
}

func publicModelUsages(rows []ModelUsage) []ModelUsage {
	if rows == nil {
		return nil
	}
	out := make([]ModelUsage, len(rows))
	for i, row := range rows {
		out[i] = ModelUsage{Model: row.Model, Harness: row.Harness, Usage: publicUsages(row.Usage)}
	}
	return out
}

func publicLimits(rows []usage.Limit) []usage.Limit {
	if rows == nil {
		return nil
	}
	out := make([]usage.Limit, len(rows))
	for i, row := range rows {
		out[i] = usage.Limit{
			Kind: row.Kind, Name: row.Name, Balance: row.Balance,
			ResetsAt: row.ResetsAt, AsOf: row.AsOf, Source: row.Source, Reason: row.Reason, Since: row.Since,
			Bucket: row.Bucket, UsedPercent: row.UsedPercent, WindowMinutes: row.WindowMinutes,
			Unlimited: row.Unlimited, Used: row.Used, Cap: row.Cap,
			RemainingPercent: row.RemainingPercent, Status: row.Status, Past: row.Past,
			ProjectedRunout: row.ProjectedRunout,
		}
	}
	return out
}

func publicSeatTurn(row SeatTurns) SeatTurns {
	return SeatTurns{
		Session: row.Session, Handle: row.Handle,
		DoorbellTurns: row.DoorbellTurns, OwnerTurns: row.OwnerTurns,
		DoorbellCost: row.DoorbellCost, OwnerCost: row.OwnerCost,
		DoorbellMedian:        row.DoorbellMedian,
		DoorbellListPriceCost: row.DoorbellListPriceCost, OwnerListPriceCost: row.OwnerListPriceCost,
		DoorbellListPriceMedian: row.DoorbellListPriceMedian, PromptsSince: row.PromptsSince,
		Unmeasured: row.Unmeasured, UnmeasuredHarness: row.UnmeasuredHarness,
		TruncatedPrompts: row.TruncatedPrompts,
		DoorbellUnpriced: row.DoorbellUnpriced, OwnerUnpriced: row.OwnerUnpriced,
		DoorbellListPriceUnpriced: row.DoorbellListPriceUnpriced,
		OwnerListPriceUnpriced:    row.OwnerListPriceUnpriced,
	}
}

func publicUsageView(labelKey []byte, view *UsageView) *UsageView {
	if view == nil {
		return nil
	}
	out := &UsageView{
		Fleet: publicUsages(view.Fleet), TurnCoverage: append([]string(nil), view.TurnCoverage...),
		FleetModels: publicModelUsages(view.FleetModels), PricesAsOf: view.PricesAsOf,
		HeldSince: view.HeldSince, NotReadWhy: view.NotReadWhy,
	}
	if view.Accounts != nil {
		out.Accounts = make([]AccountUsage, 0, len(view.Accounts))
	}
	for _, row := range view.FleetByKind {
		out.FleetByKind = append(out.FleetByKind, FleetKind{
			Kind: row.Kind, Usage: publicUsages(row.Usage), Models: publicModelUsages(row.Models),
		})
	}
	for _, row := range view.SeatTurns {
		out.SeatTurns = append(out.SeatTurns, publicSeatTurn(row))
	}
	for _, account := range view.Accounts {
		outAccount := AccountUsage{
			Key: publicAccountUsageKey(labelKey, account), Harness: account.Harness, Limits: publicLimits(account.Limits),
			Other: publicUsages(account.Other), OtherSessions: account.OtherSessions,
			Models: publicModelUsages(account.Models), Partial: account.Partial, Detail: account.Detail,
			Kind: account.Kind, KindSource: account.KindSource, Plan: account.Plan, RemoteKey: account.RemoteKey,
			Provider: account.Provider, Label: account.Label, Active: account.Active,
			ActiveHomes: account.ActiveHomes, Unattributed: account.Unattributed,
			Unlisted: account.Unlisted, Listed: account.Listed,
		}
		if account.ActiveHomes != nil {
			outAccount.ActiveHomes = make([]string, len(account.ActiveHomes))
			home, _ := os.UserHomeDir()
			for i, path := range account.ActiveHomes {
				outAccount.ActiveHomes[i] = teamCwd(path, home)
			}
		}
		if account.Workers != nil {
			outAccount.Workers = make([]WorkerUsage, 0, len(account.Workers))
		}
		for _, worker := range account.Workers {
			outAccount.Workers = append(outAccount.Workers, WorkerUsage{
				Session: worker.Session, Handle: worker.Handle, Usage: publicUsages(worker.Usage),
				Models: publicModelUsages(worker.Models),
			})
		}
		out.Accounts = append(out.Accounts, outAccount)
	}
	return out
}

// ModelObservations exposes private acquisition facts without making them
// part of the public model or any rendered usage face.
func (v *UsageView) ModelObservations() []usage.ModelObservation {
	if v == nil {
		return nil
	}
	return slices.Clone(v.modelObservations)
}

// ModelUses exposes the seats' model uses to the acquisition only.
func (v *UsageView) ModelUses() usage.ModelUses {
	if v == nil {
		return nil
	}
	return v.modelUses
}

// UsageMapping maps each harness session an AMQ record ties to a worker.
// Spend is history, so ready and revoked records attribute it; uncertain
// ones do not. A harness session two records tie to different workers
// attributes to neither.
func UsageMapping(convs []Conversation) usage.Mapping {
	return conversationMapping(convs, "ready", "revoked")
}

// ModelUseMapping is UsageMapping plus the last conversation of each stopped
// seat. A current record of the same conversation wins over a stopped one.
func ModelUseMapping(convs []Conversation) usage.Mapping {
	mapping := conversationMapping(convs, "stopped")
	for _, c := range convs {
		if c.State != "stopped" {
			delete(mapping, usage.SessionRef{Harness: c.Provider, ID: c.ID})
		}
	}
	maps.Copy(mapping, UsageMapping(convs))
	return mapping
}

func conversationMapping(convs []Conversation, states ...string) usage.Mapping {
	out := usage.Mapping{}
	conflict := map[usage.SessionRef]bool{}
	for _, c := range convs {
		if !slices.Contains(states, c.State) {
			continue
		}
		ref := usage.SessionRef{Harness: c.Provider, ID: c.ID}
		key := usage.RosterKey{Session: c.Session, Handle: c.Handle}
		if prev, ok := out[ref]; ok && prev != key {
			conflict[ref] = true
		}
		out[ref] = key
	}
	for ref := range conflict {
		delete(out, ref)
	}
	return out
}

// UsageSessionFiles collects recorded session_file paths from ready seats,
// keyed by provider, deduplicated in order.
func UsageSessionFiles(convs []Conversation) map[string][]string {
	var out map[string][]string
	seen := map[[2]string]bool{}
	for _, c := range convs {
		if c.State != "ready" || c.Provider == "" || c.SessionFile == "" {
			continue
		}
		k := [2]string{c.Provider, c.SessionFile}
		if seen[k] {
			continue
		}
		seen[k] = true
		if out == nil {
			out = map[string][]string{}
		}
		out[c.Provider] = append(out[c.Provider], c.SessionFile)
	}
	return out
}

// readyModelStops keeps the stops of the ready Pi conversations, each by the
// session file its conversation records.
func readyModelStops(convs []Conversation, stops map[string]usage.PiModelStop) map[string]usage.PiModelStop {
	var out map[string]usage.PiModelStop
	for _, c := range convs {
		stop, ok := stops[c.SessionFile]
		if !ok || c.State != "ready" || c.Provider != usage.Pi || stop.SessionID != c.ID {
			continue
		}
		if out == nil {
			out = make(map[string]usage.PiModelStop)
		}
		out[c.SessionFile] = stop
	}
	return out
}

// WithCurrent returns the view as one pass publishes it: stops are the model
// stops that pass read, and observations the native evidence of the read
// that made the view, with the model uses it found. A set heldSince marks
// figures no newer read replaced.
func (v UsageView) WithCurrent(convs []Conversation, stops map[string]usage.PiModelStop, observations []usage.ModelObservation, uses usage.ModelUses, heldSince time.Time) *UsageView {
	v.ModelStops = readyModelStops(convs, stops)
	v.modelObservations, v.modelUses = observations, uses
	if v.HeldSince.IsZero() {
		v.HeldSince = heldSince
	}
	return &v
}

const usageReadFailed = "The usage read failed in this snapshot."

// UnreadUsage is the view of a watch that has no figures yet: its first read
// is not finished, or failed.
func UnreadUsage(failed bool) *UsageView {
	why := "The first usage read is not finished yet."
	if failed {
		why = usageReadFailed
	}
	return &UsageView{Fleet: []Usage{}, Accounts: []AccountUsage{}, FleetModels: []ModelUsage{}, NotReadWhy: why}
}

// ReadAt is the clock of the read that measured the view's spend, or zero
// for a view that has no fleet figure.
func (v *UsageView) ReadAt() time.Time {
	if v == nil || len(v.Fleet) == 0 {
		return time.Time{}
	}
	return v.Fleet[0].WindowTo
}

// WithUsage adds the usage report to the model: per account limits, per
// worker spend through mapping, the rest as the account's other sessions,
// and the fleet total. Accounts align their windows to their own resets, so
// the fleet sums every session over the trailing windows instead: a sum
// never mixes window definitions. It is pure; r.Now dates the windows.
func WithUsage(m Model, r usage.Report, mapping usage.Mapping) Model {
	return WithUsageModelObservations(m, r, mapping, r.ModelObservations(mapping))
}

// WithUsageModelObservations accepts native evidence derived before plan
// enrichment splits physical homes into account groups. The usage projection
// and its private observations therefore retain their distinct scan facts.
func WithUsageModelObservations(m Model, r usage.Report, mapping usage.Mapping, observations []usage.ModelObservation) Model {
	view := &UsageView{Accounts: []AccountUsage{}, FleetModels: []ModelUsage{}, PricesAsOf: r.PricesAsOf,
		modelObservations: slices.Clone(observations)}
	view.ModelStops = readyModelStops(m.Conversations, r.PiModelStops)
	trailing := trailingWindows(r.Now)
	fleetModels := modelSums{}
	// Fleet is the per-kind sums summed over every account. Each kind's
	// sum travels the same windows and makeUsage call; the total and the
	// kinds share the same loop, never two copies of the rule.
	kindOrder := []usage.AccountKind{usage.KindSubscription, usage.KindMetered, usage.KindInternal, usage.KindUnknown}
	byKind := map[usage.AccountKind]*fleetSum{usage.KindUnknown: newFleetSum(trailing)}
	total := newFleetSum(trailing)
	seatUnmeasured := map[usage.RosterKey]bool{}
	seatUnmeasuredHarness := map[usage.RosterKey]string{}
	seatTurns := map[usage.RosterKey]*usage.Turns{}
	for _, a := range r.Accounts {
		k := accountKind(a)
		if _, ok := byKind[k]; !ok {
			byKind[k] = newFleetSum(trailing)
		}
		windows := accountWindows(a, r.Now)
		au := AccountUsage{Key: a.Key, Harness: a.Harness, Limits: a.Limits, Workers: []WorkerUsage{}, Partial: a.Partial(), Detail: a.Detail, Unlisted: a.Unlisted, Listed: a.Listed, Kind: a.Kind, KindSource: a.KindSource, Plan: a.Plan, RemoteKey: a.RemoteKey, Provider: a.Provider, Label: a.Label, Active: a.Active, ActiveHomes: a.ActiveHomes, Unattributed: a.Unattributed}
		// ProjectedRunout is the time the current pace exhausts the window
		// when it is before the reset; nothing else is a pace claim.
		au.Limits = append([]usage.Limit(nil), au.Limits...)
		for i := range au.Limits {
			au.Limits[i].ProjectedRunout = projectedRunout(au.Limits[i])
		}
		if au.Limits == nil {
			au.Limits = []usage.Limit{}
		}
		workers := map[usage.RosterKey]*WorkerUsage{}
		other := make([]usage.Counts, len(windows))
		otherAsOf := make([]time.Time, len(windows))
		otherSpend := spendState{}
		workerSpend := map[usage.RosterKey]*spendState{}
		workerCounts := map[usage.RosterKey][]usage.Counts{}
		workerModels := map[usage.RosterKey]modelSums{}
		workerAsOf := map[usage.RosterKey][]time.Time{}
		workerLast := map[usage.RosterKey]*lastCounts{}
		models := modelSums{}
		for _, s := range a.Sessions {
			// A session with a reason and no counts marks the fleet state
			// only: it has no worker row and is not one of the account's
			// other sessions.
			if !s.Counted() {
				if s.Unknown != "" {
					total.note(s)
					byKind[accountKind(a)].note(s)
				}
				continue
			}
			addModelSpend(s, windows, au.Partial, models)
			addModelSpend(s, trailing, au.Partial, fleetModels, byKind[k].models)
			key, mapped := mapping[usage.SessionRef{Harness: s.Harness, ID: s.ID}]
			var t *usage.Turns
			if mapped {
				if workerModels[key] == nil {
					workerModels[key] = modelSums{}
				}
				addModelSpend(s, trailing, au.Partial, workerModels[key])
				t = s.Turns(trailing[len(trailing)-1].from, trailing[len(trailing)-1].to)
			}
			if t != nil {
				if seatTurns[key] == nil {
					seatTurns[key] = &usage.Turns{}
				}
				mergeTurns(seatTurns[key], t)
			} else if mapped && s.Counted() && !s.HasPrompts() {
				// A session that spent but read no prompt rows is not
				// measured: named once in the coverage note. Spend with
				// no worker behind it is the account's other sessions:
				// no seat row, no turn row, no unmeasured mark.
				seatUnmeasured[key] = true
				seatUnmeasuredHarness[key] = a.Harness
			}
			if mapped {
				w := workers[key]
				if w == nil {
					w = &WorkerUsage{Session: key.Session, Handle: key.Handle}
					workers[key] = w
					workerCounts[key] = make([]usage.Counts, len(windows))
					workerAsOf[key] = make([]time.Time, len(windows))
					workerSpend[key] = &spendState{}
					workerLast[key] = &lastCounts{}
				}
				w.Sessions = append(w.Sessions, s.ID)
				workerSpend[key].note(s)
				if last, at := s.Last(); !at.IsZero() {
					workerLast[key].addCounts(last, at)
				}
			} else {
				au.OtherSessions++
				otherSpend.note(s)
			}
			total.add(s, trailing)
			byKind[accountKind(a)].add(s, trailing)
			for i, win := range windows {
				c, asOf := s.Totals(win.from, win.to)
				if mapped {
					workerCounts[key][i] = usage.Add(workerCounts[key][i], c)
					workerAsOf[key][i] = later(workerAsOf[key][i], asOf)
				} else {
					other[i] = usage.Add(other[i], c)
					otherAsOf[i] = later(otherAsOf[i], asOf)
				}
			}
		}
		for key, w := range workers {
			w.Models = workerModels[key].view(trailing)
			for i, win := range windows {
				w.Usage = append(w.Usage, makeUsage(win, workerCounts[key][i], workerAsOf[key][i], au.Partial, workerSpend[key].unknown()))
			}
			// The worker's latest response is the newest counted response of
			// its sessions, whatever window it falls in; every window row
			// carries it, so a per-window row stays self-describing.
			for i := range w.Usage {
				w.Usage[i].LastContextTokens, w.Usage[i].LastAt = workerLast[key].tokens, workerLast[key].at
			}
			au.Workers = append(au.Workers, *w)
		}
		sort.Slice(au.Workers, func(i, j int) bool {
			if au.Workers[i].Session != au.Workers[j].Session {
				return au.Workers[i].Session < au.Workers[j].Session
			}
			return au.Workers[i].Handle < au.Workers[j].Handle
		})
		for i, win := range windows {
			au.Other = append(au.Other, makeUsage(win, other[i], otherAsOf[i], au.Partial, otherSpend.unknown()))
		}
		au.Models = models.view(windows)
		au.ListedIDs = a.ListedIDs
		fleetPartialFor(total, byKind, au)
		view.Accounts = append(view.Accounts, au)
	}
	if len(r.Accounts) > 0 {
		view.Fleet = total.usage(trailing)
		for _, k := range kindOrder {
			sum, ok := byKind[k]
			if !ok || sum.empty() {
				continue
			}
			view.FleetByKind = append(view.FleetByKind, FleetKind{Kind: k, Usage: sum.usage(trailing), Models: sum.models.view(trailing)})
		}
		view.FleetModels = fleetModels.view(trailing)
		view.SeatTurns = seatTurnsView(seatTurns, seatUnmeasured, seatUnmeasuredHarness)
		named := map[usage.RosterKey]bool{}
		for key := range seatTurns {
			named[key] = true
		}
		view.TurnCoverage = turnCoverage(seatUnmeasured, named, seatUnmeasuredHarness)
	}
	m.Usage = view
	attachUsage(&m)
	return m
}

// attachUsage marks each reached limit its account spent tokens after as
// past, and puts each worker's spend, summed over its accounts, and its
// account's reached limit on the worker's roster entry. A limit travels with
// the newest activity of its own account, so one account's spend never
// rebuts another account's limit; a worker on several limited accounts gets
// one that no later activity rebuts, when there is one. It reads only
// m.Usage, so a model projected from a stored usage view carries the same
// roster facts as the model the view was computed on.
func attachUsage(m *Model) {
	if m.Usage == nil {
		return
	}
	// The view may be a stored snapshot's; the marks go on a copy.
	view := *m.Usage
	view.Accounts = slices.Clone(view.Accounts)
	m.Usage = &view
	stopped := make(map[usage.RosterKey]usage.PiModelStop)
	for _, c := range m.Conversations {
		if stop, ok := view.ModelStops[c.SessionFile]; ok && c.State == "ready" && c.Provider == usage.Pi && c.ID == stop.SessionID && (stop.Detail != "" || stop.Completed) {
			stopped[usage.RosterKey{Session: c.Session, Handle: c.Handle}] = stop
		}
	}
	perWorker := map[usage.RosterKey][]Usage{}
	type accountLimit struct {
		limit  *usage.Limit
		active time.Time
	}
	reached := map[usage.RosterKey]accountLimit{}
	for k := range m.Usage.Accounts {
		a := &m.Usage.Accounts[k]
		var newest time.Time
		for _, u := range a.Other {
			newest = later(newest, u.AsOf)
		}
		for _, w := range a.Workers {
			for _, u := range w.Usage {
				newest = later(newest, u.AsOf)
			}
		}
		a.Limits = slices.Clone(a.Limits)
		for i := range a.Limits {
			if l := &a.Limits[i]; l.Kind == "reached" {
				l.Past = newest.After(l.AsOf)
			}
		}
		limit := reachedLimit(a.Limits, m.GeneratedAt)
		for _, w := range a.Workers {
			key := usage.RosterKey{Session: w.Session, Handle: w.Handle}
			perWorker[key] = sumUsage(perWorker[key], w.Usage)
			if limit == nil {
				continue
			}
			cur, ok := reached[key]
			if !ok || (cur.active.After(cur.limit.AsOf) && !newest.After(limit.AsOf)) {
				reached[key] = accountLimit{limit: limit, active: newest}
			}
		}
	}
	for i := range m.Roster {
		for _, agents := range [][]RosterAgent{m.Roster[i].Agents, m.Roster[i].Quiet} {
			for j := range agents {
				a := &agents[j]
				key := usage.RosterKey{Session: a.Session, Handle: a.Handle}
				a.modelError, a.modelStop = "", stopped[key]
				if !a.modelStop.InFlight {
					a.modelError = a.modelStop.Detail
				}
				a.Usage, a.LimitReached, a.AccountActiveAt = perWorker[key], reached[key].limit, reached[key].active
			}
		}
	}
}

// reachedLimit is the account's reached limit whose reset has not passed.
// A Past limit remains attached so Floor can explain the newer activity.
func reachedLimit(ls []usage.Limit, now time.Time) *usage.Limit {
	for i := range ls {
		if ls[i].Kind == "reached" && !limitResetPassed(ls[i], now) {
			l := ls[i]
			return &l
		}
	}
	return nil
}

// limitResetPassed says whether the provider's known reset has arrived.
func limitResetPassed(l usage.Limit, now time.Time) bool {
	return l.ResetsAt != nil && !l.ResetsAt.After(now)
}

// reachedLimitInForce says whether a reported limit still holds at the
// display time. A known reset ends it even before a newer account reading.
func reachedLimitInForce(l usage.Limit, now time.Time) bool {
	return l.Kind == "reached" && !l.Past && !limitResetPassed(l, now)
}

type window struct {
	name, label string
	from, to    time.Time
}

// trailingWindows are the 5 h and 7 d windows that end now.
func trailingWindows(now time.Time) []window {
	return []window{
		{name: usage.Window5h, label: "last 5 h", from: now.Add(-5 * time.Hour), to: now},
		{name: usage.Window7d, label: "last 7 d", from: now.Add(-7 * 24 * time.Hour), to: now},
	}
}

// accountWindows are the account's 5 h and 7 d windows: aligned to a
// reported reset when the account has one ahead, else trailing.
func accountWindows(a usage.Account, now time.Time) []window {
	ws := trailingWindows(now)
	for _, l := range a.Limits {
		if l.ResetsAt == nil || !l.ResetsAt.After(now) {
			continue
		}
		switch l.Name {
		case "five_hour", facts.Window5h:
			ws[0].from, ws[0].label = l.ResetsAt.Add(-5*time.Hour), "5 h window"
		case "seven_day", facts.WindowWeekly:
			ws[1].from, ws[1].label = l.ResetsAt.Add(-7*24*time.Hour), "7 d window"
		}
	}
	return ws
}

// FleetKind is one account kind's fleet spend across the trailing
// windows. FleetByKind splits Fleet: each usage row across kinds sums
// to Fleet for that window.
type FleetKind struct {
	Kind   usage.AccountKind `json:"kind"`
	Usage  []Usage           `json:"usage"`
	Models []ModelUsage      `json:"models,omitempty"`
}

// fleetSum holds per-window counts, as-of stamps and the spend state for
// one class of accounts (the fleet total, or one kind). makeUsage
// materialises it on read; there is one rule shared with the account and
// worker rows.
type fleetSum struct {
	models  modelSums
	counts  []usage.Counts
	asOf    []time.Time
	spend   spendState
	partial bool
}

func newFleetSum(windows []window) *fleetSum {
	return &fleetSum{models: modelSums{}, counts: make([]usage.Counts, len(windows)), asOf: make([]time.Time, len(windows))}
}

func (fs *fleetSum) note(s usage.Session) { fs.spend.note(s) }

// add notes the session and adds its per-window counted rows. Called for
// the fleet total and for the session's account-kind sum.
func (fs *fleetSum) add(s usage.Session, windows []window) {
	fs.spend.note(s)
	for i, win := range windows {
		c, asOf := s.Totals(win.from, win.to)
		fs.counts[i] = usage.Add(fs.counts[i], c)
		fs.asOf[i] = later(fs.asOf[i], asOf)
	}
}

func (fs *fleetSum) usage(windows []window) []Usage {
	out := make([]Usage, len(windows))
	for i, win := range windows {
		out[i] = makeUsage(win, fs.counts[i], fs.asOf[i], fs.partial, fs.spend.unknown())
	}
	return out
}

func (fs *fleetSum) empty() bool {
	for _, c := range fs.counts {
		if c.In != 0 || c.Out != 0 || c.CacheRead != 0 || c.CacheWrite != 0 || c.Unpriced != 0 || c.Fresh() != 0 {
			return false
		}
	}
	return fs.spend.unknown() == ""
}

// accountKind reports the bucket an account belongs to; an unset Kind
// groups under unknown.
func accountKind(a usage.Account) usage.AccountKind {
	if a.Kind == "" {
		return usage.KindUnknown
	}
	return a.Kind
}

// fleetPartialFor ORs a partial account into every fleet sum it
// contributed to; the total always picks it up.
func fleetPartialFor(total *fleetSum, byKind map[usage.AccountKind]*fleetSum, a AccountUsage) {
	if !a.Partial {
		return
	}
	total.partial = true
	k := a.Kind
	if k == "" {
		k = usage.KindUnknown
	}
	if sum, ok := byKind[k]; ok {
		sum.partial = true
	}
}

type spendState struct {
	counted bool
	reason  string
}

func (st *spendState) note(s usage.Session) {
	if s.Unknown == "" || s.Counted() {
		st.counted = true
	}
	if st.reason == "" {
		st.reason = s.Unknown
	}
}

// unknown is the reason the total is unknown: only when nothing behind it
// was counted.
func (st *spendState) unknown() string {
	if st.counted {
		return ""
	}
	return st.reason
}

func makeUsage(w window, c usage.Counts, asOf time.Time, partial bool, unknown string) Usage {
	return Usage{
		Window: w.name, WindowFrom: w.from.UTC(), WindowTo: w.to.UTC(), Label: w.label,
		In: c.In, CacheRead: c.CacheRead, CacheWrite: c.CacheWrite,
		CacheWrite5m: c.CacheWrite5m, CacheWrite1h: c.CacheWrite1h, CacheWriteUnknownTTL: c.CacheWriteUnknownTTL,
		CacheWrite5mListPriceUSD: c.CacheWrite5mListPrice, CacheWrite1hListPriceUSD: c.CacheWrite1hListPrice,
		CacheWrite5mUnpriced: c.CacheWrite5mUnpriced, CacheWrite1hUnpriced: c.CacheWrite1hUnpriced,
		Out: c.Out, Fresh: c.Fresh(),
		CostUSD: c.Cost, CostKind: c.CostKind, ListPriceUSD: c.ListPrice, ListPriceKind: c.ListPriceKind,
		Unpriced: c.Unpriced, ListPriceUnpriced: c.ListPriceUnpricedTokens(), AsOf: asOf, Partial: partial || unknown != "", Unknown: unknown,
	}
}

// modelSums sums sessions per harness and model, window by window. A sum
// is partial only when an account that spent that model is partial.
type modelSums map[modelKey]*modelSum

type modelKey struct{ harness, model string }

type modelSum struct {
	counts  []usage.Counts
	partial bool
}

func addModelSpend(s usage.Session, windows []window, partial bool, totals ...modelSums) {
	for i, win := range windows {
		for model, c := range s.ByModel(win.from, win.to) {
			k := modelKey{harness: s.Harness, model: model}
			for _, ms := range totals {
				if ms[k] == nil {
					ms[k] = &modelSum{counts: make([]usage.Counts, len(windows))}
				}
				ms[k].counts[i] = usage.Add(ms[k].counts[i], c)
				ms[k].partial = ms[k].partial || partial
			}
		}
	}
}

// view lists the models with spend, largest cost in the last window first,
// then most tokens, so every face lists them in one order.
func (ms modelSums) view(windows []window) []ModelUsage {
	out := []ModelUsage{}
	for k, sum := range ms {
		mu := ModelUsage{Model: k.model, Harness: k.harness}
		for i, win := range windows {
			mu.Usage = append(mu.Usage, makeUsage(win, sum.counts[i], time.Time{}, sum.partial, ""))
		}
		out = append(out, mu)
	}
	last := len(windows) - 1
	cost := func(u Usage) float64 {
		if u.CostUSD == nil {
			return 0
		}
		return *u.CostUSD
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Usage[last], out[j].Usage[last]
		switch {
		case cost(a) != cost(b):
			return cost(a) > cost(b)
		case a.Fresh+a.CacheRead != b.Fresh+b.CacheRead:
			return a.Fresh+a.CacheRead > b.Fresh+b.CacheRead
		case out[i].Harness != out[j].Harness:
			return out[i].Harness < out[j].Harness
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// lastCounts keeps the newest counted response across sessions: the one
// fact a sum cannot carry.
type lastCounts struct {
	tokens int64
	at     time.Time
}

func (lc *lastCounts) addCounts(c usage.Counts, at time.Time) {
	if at.After(lc.at) {
		lc.tokens, lc.at = c.In+c.CacheRead+c.CacheWrite, at
	}
}

// sumUsage adds b into a window by window. The first operand's labels win;
// a sum of differently aligned windows says so and starts at the earlier.
func sumUsage(a, b []Usage) []Usage {
	if a == nil {
		return append([]Usage(nil), b...)
	}
	for i := range a {
		if i >= len(b) {
			break
		}
		x, y := a[i], b[i]
		// An unknown total adds nothing but makes the sum a lower bound;
		// the sum stays unknown only when both sides are.
		switch {
		case x.Unknown != "" && y.Unknown == "":
			x.Unknown, x.Partial = "", true
		case y.Unknown != "" && x.Unknown == "":
			x.Partial = true
		}
		x.In += y.In
		x.CacheRead += y.CacheRead
		x.CacheWrite += y.CacheWrite
		x.CacheWrite5m += y.CacheWrite5m
		x.CacheWrite1h += y.CacheWrite1h
		x.CacheWriteUnknownTTL += y.CacheWriteUnknownTTL
		x.CacheWrite5mUnpriced += y.CacheWrite5mUnpriced
		x.CacheWrite1hUnpriced += y.CacheWrite1hUnpriced
		x.CacheWrite5mListPriceUSD = usage.AddOptFloat(x.CacheWrite5mListPriceUSD, y.CacheWrite5mListPriceUSD)
		x.CacheWrite1hListPriceUSD = usage.AddOptFloat(x.CacheWrite1hListPriceUSD, y.CacheWrite1hListPriceUSD)
		x.Out += y.Out
		x.Fresh += y.Fresh
		x.Unpriced += y.Unpriced
		x.ListPriceUnpriced += y.ListPriceUnpriced
		if y.CostUSD != nil {
			sum := *y.CostUSD
			if x.CostUSD != nil {
				sum += *x.CostUSD
			}
			x.CostUSD = &sum
			if x.CostKind != y.CostKind && x.CostKind != "" {
				x.CostKind = "mixed estimates and billed"
			} else {
				x.CostKind = y.CostKind
			}
		}
		if y.ListPriceUSD != nil {
			sum := *y.ListPriceUSD
			if x.ListPriceUSD != nil {
				sum += *x.ListPriceUSD
			}
			x.ListPriceUSD = &sum
			if x.ListPriceKind != y.ListPriceKind && x.ListPriceKind != "" {
				x.ListPriceKind = "mixed estimates and billed"
			} else {
				x.ListPriceKind = y.ListPriceKind
			}
		}
		x.AsOf = later(x.AsOf, y.AsOf)
		x.Partial = x.Partial || y.Partial
		// The latest response is the newer one, whatever account spent it.
		if y.LastAt.After(x.LastAt) {
			x.LastContextTokens, x.LastAt = y.LastContextTokens, y.LastAt
		}
		if !x.WindowFrom.Equal(y.WindowFrom) {
			x.Label = windowName(x.Window) + ", windows differ by account"
			x.WindowFrom = earlier(x.WindowFrom, y.WindowFrom)
		}
		x.WindowTo = later(x.WindowTo, y.WindowTo)
		a[i] = x
	}
	return a
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// mergeTurns folds one session's turns into a seat's running totals.
func mergeTurns(into, from *usage.Turns) {
	into.Truncated += from.Truncated
	if !from.From.IsZero() && (into.From.IsZero() || from.From.Before(into.From)) {
		into.From = from.From
	}
	into.Doorbell.Turns += from.Doorbell.Turns
	into.Doorbell.Counts = usage.Add(into.Doorbell.Counts, from.Doorbell.Counts)
	into.Owner.Turns += from.Owner.Turns
	into.Owner.Counts = usage.Add(into.Owner.Counts, from.Owner.Counts)
	into.DoorbellTurns = append(into.DoorbellTurns, from.DoorbellTurns...)
	into.OwnerTurns = append(into.OwnerTurns, from.OwnerTurns...)
}

// seatTurnsView writes the per-seat turn objects, largest doorbell cost
// first. Only mapped seats appear: spend with no worker behind it is the
// account's other sessions, not a seat.
func seatTurnsView(seatTurns map[usage.RosterKey]*usage.Turns, unmeasured map[usage.RosterKey]bool, harness map[usage.RosterKey]string) []SeatTurns {
	var out []SeatTurns
	for key, t := range seatTurns {
		st := SeatTurns{
			Session:          key.Session,
			Handle:           key.Handle,
			DoorbellTurns:    t.Doorbell.Turns,
			OwnerTurns:       t.Owner.Turns,
			PromptsSince:     t.From,
			TruncatedPrompts: t.Truncated,
		}
		if unmeasured[key] {
			st.Unmeasured, st.UnmeasuredHarness = 1, harness[key]
		}
		st.DoorbellCost = t.Doorbell.Cost
		st.OwnerCost = t.Owner.Cost
		st.DoorbellListPriceCost = t.Doorbell.ListPriceValue()
		st.OwnerListPriceCost = t.Owner.ListPriceValue()
		if t.Truncated == 0 {
			if m, ok := t.Doorbell.Median(t.DoorbellTurns); ok {
				st.DoorbellMedian = &m
			}
			if m, ok := t.Doorbell.ListPriceMedian(t.DoorbellTurns); ok {
				st.DoorbellListPriceMedian = &m
			}
		}
		st.DoorbellUnpriced = t.Doorbell.Unpriced
		st.OwnerUnpriced = t.Owner.Unpriced
		st.DoorbellListPriceUnpriced = t.Doorbell.ListPriceUnpricedTokens()
		st.OwnerListPriceUnpriced = t.Owner.ListPriceUnpricedTokens()
		out = append(out, st)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := float64(0), float64(0)
		if out[i].DoorbellCost != nil {
			a = *out[i].DoorbellCost
		}
		if out[j].DoorbellCost != nil {
			b = *out[j].DoorbellCost
		}
		if a != b {
			return a > b
		}
		if out[i].Session != out[j].Session {
			return out[i].Session < out[j].Session
		}
		return out[i].Handle < out[j].Handle
	})
	return out
}

// turnCoverage names the harnesses whose unmeasured sessions belong to no
// seat the turns table has a row for: the figures cover nobody who could
// be named. A seat with a row carries its own unmeasured mark.
func turnCoverage(unmeasured map[usage.RosterKey]bool, named map[usage.RosterKey]bool, harness map[usage.RosterKey]string) []string {
	names := map[string]bool{}
	for key := range unmeasured {
		if !unmeasured[key] || named[key] {
			continue
		}
		names[harness[key]] = true
	}
	var out []string
	for _, h := range []string{usage.Claude, usage.Codex, usage.Pi, usage.Agy} {
		if names[h] {
			out = append(out, h)
			delete(names, h)
		}
	}
	for h := range names {
		out = append(out, h)
	}
	return out
}

// projectedRunout derives a limit's projected exhaust time from the
// reported used percentage and window bounds. The function is pure in the
// reading: the elapsed time is measured at l.AsOf (when the harness said
// the percent), not at the caller's clock, so a 2-hour-old reading
// computes the same value on every watch pass and the facts digest
// holds. Returns nil when the reading is not an active window, the
// percent is at or beyond an edge, AsOf is unset or outside the window,
// or the extrapolated time is at or after the reset.
func projectedRunout(l usage.Limit) *time.Time {
	if l.Kind != "window" || l.UsedPercent == nil || l.WindowMinutes <= 0 || l.ResetsAt == nil {
		return nil
	}
	if l.AsOf.IsZero() {
		return nil
	}
	p := *l.UsedPercent
	if p <= 0 || p >= 100 {
		return nil
	}
	windowStart := l.ResetsAt.Add(-time.Duration(l.WindowMinutes) * time.Minute)
	if !l.AsOf.After(windowStart) || !l.AsOf.Before(*l.ResetsAt) {
		return nil
	}
	elapsed := l.AsOf.Sub(windowStart)
	runout := windowStart.Add(time.Duration(float64(elapsed) * 100.0 / p))
	if !runout.Before(*l.ResetsAt) {
		return nil
	}
	return &runout
}
