package board

import (
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	facts "github.com/avivsinai/agent-message-queue/usage"
)

// appServer names the Codex app-server as a limit's source.
const appServer = "app-server"

// LimitsStaleAfter is the age past which a plan limit reading is stale.
const LimitsStaleAfter = 15 * time.Minute

// WithPlanLimits joins home plan readings to the matching account. A fresh
// reading replaces old rollout facts without re-counting login or session
// totals itself; same-account homes coalesce after R has established them.
// now dates each reading's status.
func WithPlanLimits(labelKey []byte, rep usage.Report, r facts.Result, now time.Time) usage.Report {
	out := rep
	type homeRef struct{ harness, home string }
	partialHomes := map[homeRef]bool{}
	soleOwners := map[string]string{}
	for _, a := range rep.Accounts {
		if homeCoverageGap(a) {
			partialHomes[homeRef{a.Harness, usage.CanonicalHome(a.Home)}] = true
		}
		if a.Harness == usage.Claude && !a.Unlisted && a.Skipped == 0 {
			soleOwners[a.Home] = a.SoleClaudeOwner
		}
	}
	out.Accounts = splitSessionAccounts(rep.Accounts, now)
	r = joinStatuslineQuotas(out.Accounts, r)
	out.Accounts = mergeAccountHomes(out.Accounts, now)
	out.Accounts = addUnmatchedLoginHomes(out.Accounts, r, now)
	ambiguous := ambiguousClaudeOrganizations(out.Accounts)
	for i := range out.Accounts {
		a := &out.Accounts[i]
		// A collected login can join a home even without a parsed session.
		if len(partialHomes) > 0 {
			for _, h := range accountHomes(*a) {
				a.CoveragePartial = a.CoveragePartial || partialHomes[homeRef{a.Harness, usage.CanonicalHome(h)}]
			}
		}
		quotaAccount := *a
		if a.Unattributed {
			continue
		}
		if a.Provider == "" {
			a.Provider = a.Harness
		}
		provider := a.Harness
		if provider != usage.Codex && provider != usage.Claude {
			continue
		}
		if a.RemoteKey == "" && a.Provider != usage.ProviderForHarness(provider) && a.Provider != provider {
			continue
		}
		accountFacts := r
		if provider == usage.Claude && a.RemoteKey == "" {
			accountFacts, a.LastIdentityAt = claudeHomeFacts(r, a.Home, now)
			a.OrgKey, a.Plan = "", ""
		}
		applyIdentity(a, accountFacts, ambiguous)
		var subscriptionWindow bool
		a.Limits, subscriptionWindow = accountPlanLimits(quotaAccount, accountFacts, now)
		a.Limits = withEmptyReports(a.Limits, quotaAccount, accountFacts)
		if provider == usage.Claude && a.RemoteKey != "" {
			if a.Kind == usage.KindUnknown {
				applyHomeLogin(a, r, now, soleOwners)
			}
			if subscriptionWindow {
				if a.Kind != usage.KindSubscription {
					a.Plan = ""
				}
				a.Kind, a.KindSource = usage.KindSubscription, usage.KindSourceStatusline
			}
		}
	}
	applyDeclarations(labelKey, &out)
	resolveActiveHomes(out.Accounts, r, ambiguous)
	return out
}

// withEmptyReports names an account whose harness reported without numbers.
// It replaces only the generic missing-window limit: any window stays as is.
func withEmptyReports(limits []usage.Limit, a usage.Account, r facts.Result) []usage.Limit {
	if slices.ContainsFunc(limits, func(l usage.Limit) bool { return l.Kind == "window" }) {
		return limits
	}
	l := usage.Limit{Kind: "unknown", Name: "windows", Reason: "windows not reported by the harness"}
	for _, f := range r.EmptyReports {
		if f.Account.Provider != a.Harness || f.Account.Remote != a.RemoteKey || a.RemoteKey == "" && a.OrgKey != "" && f.Account.Org != a.OrgKey ||
			!slices.ContainsFunc(accountHomes(a), func(h string) bool { return sameHomePath(h, f.Account.Home) }) {
			continue
		}
		if l.Since.IsZero() || f.Value.Since.Before(l.Since) {
			l.Since = f.Value.Since
		}
		l.AsOf, l.Source = later(l.AsOf, f.Evidence.ObservedAt), f.Evidence.Source
	}
	if l.Since.IsZero() {
		return limits
	}
	out := []usage.Limit{l}
	for _, other := range limits {
		if other.Kind != "unknown" || other.Name != "windows" && other.Reason != usage.ClaudeRelayOff {
			out = append(out, other)
		}
	}
	return out
}

func isClaudeQuotaSource(source string) bool {
	return source == "claude-statusline" || source == "claude-stream"
}

// A rolling status-line window is subscription evidence only for the owner
// joined to its transcript at the observation time.
func hasCurrentClaudeWindow(r facts.Result, home, remote string, now time.Time) bool {
	for _, f := range r.Windows {
		if f.Account.Provider != usage.Claude || f.Account.Remote != remote || !sameHomePath(f.Account.Home, home) ||
			!isClaudeQuotaSource(f.Evidence.Source) || f.Value.Reported != facts.Present || f.Value.UsedPercent.Presence != facts.Present ||
			(f.Value.Kind != facts.Window5h && f.Value.Kind != facts.WindowWeekly) {
			continue
		}
		limit := usage.Limit{AsOf: f.Evidence.ObservedAt}
		if reset, ok := f.Value.ResetsAt.Get(); ok {
			limit.ResetsAt = &reset
		}
		if capFresh(&limit, now) {
			return true
		}
	}
	return false
}

// The home login can describe a named account only when the complete home
// reported that sole owner. The plan remains unknown on conflicting reads.
func applyHomeLogin(a *usage.Account, r facts.Result, now time.Time, soleOwners map[string]string) {
	var first *facts.Identity
	for _, home := range accountHomes(*a) {
		if soleOwners[home] != a.RemoteKey {
			continue
		}
		for _, f := range factsForHome(r, usage.Claude, home).Identities {
			at := f.Evidence.ObservedAt
			if f.Account.Remote != "" || at.After(now) || at.Before(now.Add(-7*24*time.Hour)) {
				continue
			}
			if first != nil && (first.Kind != f.Value.Kind || first.Plan != f.Value.Plan) {
				return
			}
			v := f.Value
			first = &v
		}
	}
	if first != nil && (first.Kind == facts.KindSubscription || first.Kind == facts.KindMetered) {
		a.Kind, a.KindSource = usage.AccountKind(first.Kind), usage.KindSourceHomeLogin
		a.Plan, _ = first.Plan.Get()
	}
}

// A Claude home without transcript IDs can own its spend. A change of
// organization within the spending window makes its billing kind uncertain.
// Only quota observed since the newest auth read describes the current login.
func claudeHomeFacts(r facts.Result, home string, now time.Time) (facts.Result, time.Time) {
	local := factsForHome(r, usage.Claude, home)
	var latest facts.Fact[facts.Identity]
	var org, kind string
	mixed := false
	for _, f := range local.Identities {
		at := f.Evidence.ObservedAt
		if f.Account.Remote != "" || at.After(now) || at.Before(now.Add(-7*24*time.Hour)) {
			continue
		}
		if f.Account.Org != "" {
			mixed = mixed || org != "" && org != f.Account.Org
			org = f.Account.Org
		}
		if f.Value.Kind != "" {
			mixed = mixed || kind != "" && kind != f.Value.Kind
			kind = f.Value.Kind
		}
		if at.After(latest.Evidence.ObservedAt) {
			latest = f
		}
	}
	local.Identities = nil
	at := latest.Evidence.ObservedAt
	if !mixed && !at.IsZero() {
		local.Identities = []facts.Fact[facts.Identity]{latest}
	}
	exclude := func(account facts.Account, observed time.Time) bool {
		return account.Remote != "" || account.Org != "" && account.Org != latest.Account.Org || mixed && observed.Before(at)
	}
	local.Windows = slices.DeleteFunc(local.Windows, func(f facts.Fact[facts.Window]) bool { return exclude(f.Account, f.Evidence.ObservedAt) })
	local.Money = slices.DeleteFunc(local.Money, func(f facts.Fact[facts.Money]) bool { return exclude(f.Account, f.Evidence.ObservedAt) })
	local.Buckets = slices.DeleteFunc(local.Buckets, func(f facts.Fact[facts.Bucket]) bool { return exclude(f.Account, f.Evidence.ObservedAt) })
	local.EmptyReports = slices.DeleteFunc(local.EmptyReports, func(f facts.Fact[facts.EmptyReport]) bool { return exclude(f.Account, f.Evidence.ObservedAt) })
	if mixed {
		for i := range local.EmptyReports {
			ownEmptyRun(&local.EmptyReports[i], at)
		}
	}
	local.Failures = append(local.Failures, r.ForHome("", "").Failures...)
	return local, at
}

// For a named login, keep the newest observation of each capability from its
// proved homes. A fresh reading in one home says nothing about the freshness
// of a different capability in another home.
func accountPlanLimits(a usage.Account, r facts.Result, now time.Time) ([]usage.Limit, bool) {
	home := a.Home
	if a.RemoteKey == "" {
		return planLimitsForAccount(a.Limits, r, a.Harness, "", a.OrgKey, home, now), false
	}
	memberHomes := accountHomes(a)
	sources := map[string]bool{}
	matches := func(acct facts.Account) bool {
		if acct.Provider != a.Harness || acct.Remote != a.RemoteKey {
			return false
		}
		for _, h := range memberHomes {
			if sameHomePath(h, acct.Home) {
				sources[acct.Home] = true
				return true
			}
		}
		return false
	}
	selected := facts.Result{Failures: r.Failures}
	selected.Windows = newestLoginReadings(r.Windows, matches, func(w facts.Window) [2]string {
		slot := w.Slot
		if slot == "" {
			slot = w.Kind
		}
		return [2]string{w.LimitID, slot}
	})
	selected.Money = newestLoginReadings(r.Money, matches, func(m facts.Money) [2]string { return [2]string{m.LimitID, m.Kind} })
	selected.Buckets = newestLoginReadings(r.Buckets, matches, func(b facts.Bucket) [2]string { return [2]string{b.LimitID, ""} })
	if len(sources) <= 1 {
		for h := range sources {
			home = h
		}
		return planLimitsForAccount(a.Limits, r, a.Harness, a.RemoteKey, a.OrgKey, home, now), hasCurrentClaudeWindow(r, home, a.RemoteKey, now)
	}
	var out []usage.Limit
	var clears []facts.Fact[facts.Bucket]
	var unknownWindows *usage.Limit
	var subscription bool
	for _, h := range slices.Sorted(maps.Keys(sources)) {
		local := selected.ForHome(a.Harness, h)
		if len(local.Windows)+len(local.Money)+len(local.Buckets) == 0 {
			continue
		}
		limits := renderPlanLimits(nil, local, r.ForHome("", "").Failures, a.Harness, h, now)
		subscription = subscription || hasCurrentClaudeWindow(selected, h, a.RemoteKey, now)
		for _, l := range limits {
			if l.Status == string(facts.StatusStale) && len(a.Limits) > 0 {
				continue
			}
			if l.Kind == "unknown" && l.Name == "windows" {
				if unknownWindows == nil || l.AsOf.After(unknownWindows.AsOf) {
					unknownWindows = &l
				}
				continue
			}
			out = append(out, l)
		}
		if len(limits) > 0 && (limits[0].Status != string(facts.StatusStale) || len(a.Limits) == 0) {
			clears = append(clears, local.Buckets...)
		}
	}
	if unknownWindows != nil && !slices.ContainsFunc(out, func(l usage.Limit) bool { return l.Kind == "window" }) {
		out = append([]usage.Limit{*unknownWindows}, out...)
	}
	if len(out) == 0 {
		return a.Limits, subscription
	}
	return mergeRolloutLimits(out, a.Limits, clears), subscription
}

// Equal-time observations use a stable source independent of configured home order.
func newestLoginReadings[T any](readings []facts.Fact[T], matches func(facts.Account) bool, key func(T) [2]string) []facts.Fact[T] {
	indices := map[[2]string]int{}
	var out []facts.Fact[T]
	for _, f := range readings {
		if !matches(f.Account) {
			continue
		}
		k := key(f.Value)
		i, ok := indices[k]
		if !ok {
			indices[k] = len(out)
			out = append(out, f)
			continue
		}
		prior := out[i]
		if f.Evidence.ObservedAt.After(prior.Evidence.ObservedAt) || f.Evidence.ObservedAt.Equal(prior.Evidence.ObservedAt) && f.Account.Home < prior.Account.Home {
			out[i] = f
		}
	}
	return out
}

func planLimitsForAccount(rollout []usage.Limit, r facts.Result, provider, remote, org, home string, now time.Time) []usage.Limit {
	all := factsForHome(r, provider, home)
	globalFailures := r.ForHome("", "").Failures
	selected := facts.Result{Failures: all.Failures}
	matches := func(a facts.Account) bool { return a.Remote == "" }
	if remote != "" {
		matches = func(a facts.Account) bool { return a.Remote == remote }
	} else if org != "" {
		matches = func(a facts.Account) bool { return a.Remote == "" && a.Org == org }
	}
	for _, f := range all.Windows {
		if matches(f.Account) {
			selected.Windows = append(selected.Windows, f)
		}
	}
	for _, f := range all.Money {
		if matches(f.Account) {
			selected.Money = append(selected.Money, f)
		}
	}
	for _, f := range all.Buckets {
		if matches(f.Account) {
			selected.Buckets = append(selected.Buckets, f)
		}
	}
	if len(selected.Windows) == 0 && len(selected.Money) == 0 && len(selected.Buckets) == 0 && (remote != "" || org != "") {
		return rollout
	}
	return renderPlanLimits(rollout, selected, globalFailures, provider, home, now)
}

func renderPlanLimits(rollout []usage.Limit, f facts.Result, globalFailures []facts.Fact[facts.Failure], provider, home string, now time.Time) []usage.Limit {
	as := facts.Assess(f, provider, home, now, LimitsStaleAfter)
	if as.Status == facts.StatusStale && futureResetObservation(f, now, as.ObservedAt) {
		as.Status = facts.StatusFresh
		if as.Failure != nil {
			as.Status = facts.StatusPartial
		}
	}
	failure := as.Failure
	if failure == nil {
		// A failure of the collection itself names no provider and
		// concerns every home.
		for _, x := range globalFailures {
			// A recovered journal is a diagnostic of the collector, not a
			// failed read: it does not mark readings made in the same pass.
			// A journal that cannot be read at all stops every pass and
			// still shows.
			if x.Value.Code == facts.FailJournalRecovered && as.Status != facts.StatusUnknown {
				continue
			}
			v := x.Value
			failure = &v
		}
	}
	if as.Status == facts.StatusUnknown {
		if failure == nil {
			return rollout
		}
		return append(append([]usage.Limit{}, rollout...), usage.Limit{
			Kind: "unknown", Name: "plan limits", Source: appServer,
			Reason: "plan facts not read (" + publicPlanFailureReason(*failure) + ")",
		})
	}
	if as.Status == facts.StatusStale && len(rollout) > 0 {
		// A stale snapshot must not replace the rollout readings or carry
		// its old flags onto the account. Rollouts hold no windows, so a
		// snapshot inside the freshness bound is the better reading even
		// when a rollout reading is newer.
		if failure == nil {
			return rollout
		}
		return append(append([]usage.Limit{}, rollout...), usage.Limit{
			Kind: "unknown", Name: "plan limits", Source: appServer,
			Reason: "plan facts not read (" + publicPlanFailureReason(*failure) + ")",
		})
	}
	status := string(as.Status)
	source := appServer
	if provider == usage.Claude {
		source = "claude-statusline"
	}
	base := func(kind, name, limitID string) usage.Limit {
		return usage.Limit{Kind: kind, Name: name, Bucket: bucketName(limitID), AsOf: as.ObservedAt, Source: source, Status: status}
	}

	windows := append([]facts.Fact[facts.Window]{}, f.Windows...)
	sort.SliceStable(windows, func(i, j int) bool {
		di, oki := windows[i].Value.DurationMinutes.Get()
		dj, okj := windows[j].Value.DurationMinutes.Get()
		if oki != okj {
			return oki
		}
		return di < dj
	})
	var out []usage.Limit
	for _, wf := range windows {
		w := wf.Value
		if w.Reported != facts.Present {
			continue
		}
		l := base("window", w.Kind, w.LimitID)
		l.AsOf = wf.Evidence.ObservedAt
		if isClaudeQuotaSource(wf.Evidence.Source) {
			l.Source = wf.Evidence.Source
		}
		if p, ok := w.UsedPercent.Get(); ok {
			l.UsedPercent = &p
		}
		if d, ok := w.DurationMinutes.Get(); ok {
			l.WindowMinutes = d
		}
		if t, ok := w.ResetsAt.Get(); ok {
			l.ResetsAt = &t
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		l := base("unknown", "windows", "")
		l.Reason = "windows not reported by the harness"
		out = append(out, l)
	}
	for _, b := range f.Buckets {
		if reached, ok := b.Value.Reached.Get(); ok {
			l := base("reached", reached, b.Value.LimitID)
			l.AsOf = b.Evidence.ObservedAt
			if reached == codexRateLimitReached {
				l.ResetsAt = exhaustedWindowsReset(out, l)
			}
			out = append(out, l)
		}
	}
	for _, mf := range f.Money {
		m := mf.Value
		switch m.Kind {
		case facts.MoneyBalance:
			l := base("credits", "credits", m.LimitID)
			l.Unlimited = m.Unlimited.Value && m.Unlimited.Presence == facts.Present
			l.Balance = m.Amount.Value
			if !l.Unlimited && m.Amount.Presence != facts.Present {
				l = base("unknown", "credits", m.LimitID)
				l.Reason = "credit balance not reported in the app-server reply"
			}
			l.AsOf = mf.Evidence.ObservedAt
			out = append(out, l)
		case facts.MoneyCap:
			if m.Amount.Presence != facts.Present || m.Limit.Presence != facts.Present {
				l := base("unknown", "spend cap", m.LimitID)
				l.AsOf = mf.Evidence.ObservedAt
				l.Reason = "spend cap not reported in the app-server reply"
				out = append(out, l)
				continue
			}
			l := base("cap", "spend cap", m.LimitID)
			l.AsOf = mf.Evidence.ObservedAt
			l.Used, l.Cap = m.Amount.Value, m.Limit.Value
			if p, ok := m.RemainingPercent.Get(); ok {
				l.RemainingPercent = &p
			}
			if t, ok := m.ResetsAt.Get(); ok {
				l.ResetsAt = &t
			}
			out = append(out, l)
		}
	}
	out = mergeRolloutLimits(out, rollout, f.Buckets)
	if failure != nil {
		l := base("unknown", "plan limits", "")
		l.Reason = "last app-server read failed (" + publicPlanFailureReason(*failure) + ")"
		out = append(out, l)
	}
	return out
}

// codexRateLimitReached is the reached type of a bucket whose plan windows are
// used up. The other types name credits or a spend cap, which no window resets.
const codexRateLimitReached = "rate_limit_reached"

// exhaustedWindowsReset is when the last used-up window of the reached limit's
// bucket resets. Only windows of the same reading count, and one used-up
// window without a reset leaves the time unknown.
func exhaustedWindowsReset(limits []usage.Limit, reached usage.Limit) *time.Time {
	var last *time.Time
	for _, w := range limits {
		if w.Kind != "window" || w.Bucket != reached.Bucket || !w.AsOf.Equal(reached.AsOf) || w.UsedPercent == nil || *w.UsedPercent < 100 {
			continue
		}
		if w.ResetsAt == nil {
			return nil
		}
		if last == nil || w.ResetsAt.After(*last) {
			last = w.ResetsAt
		}
	}
	return last
}

func sessionCoverageGap(s usage.Session) bool { return s.CoveragePartial }

func homeCoverageGap(a usage.Account) bool {
	return a.CoveragePartial || a.Read < a.Files || a.Unverified > 0 || a.Skipped > 0 || a.Unlisted ||
		a.Unresolved > 0 && !slices.ContainsFunc(a.Sessions, sessionCoverageGap)
}

func splitSessionAccounts(in []usage.Account, now time.Time) []usage.Account {
	var out []usage.Account
	for _, home := range in {
		type login struct{ provider, remote string }
		groups := map[login][]usage.Session{}
		named := map[string]bool{}
		for _, session := range home.Sessions {
			if session.Provider == "" {
				session.Provider = usage.ProviderForHarness(home.Harness)
			}
			k := login{session.Provider, session.RemoteKey}
			groups[k] = append(groups[k], session)
			if session.RemoteKey != "" {
				named[session.Provider] = true
			}
		}
		observations := map[login][]usage.LimitObservation{}
		for _, obs := range home.LimitObservations {
			k := login{obs.Provider, obs.RemoteKey}
			observations[k] = append(observations[k], obs)
			if _, exists := groups[k]; !exists {
				groups[k] = nil
			}
			if k.remote != "" {
				named[k.provider] = true
			}
		}
		if len(groups) == 0 {
			if home.Provider == "" {
				home.Provider = usage.ProviderForHarness(home.Harness)
			}
			if home.Home != "" {
				home.Key = usage.AccountKey(home.Harness, home.Provider, home.Home, home.RemoteKey)
			}
			out = append(out, home)
			continue
		}
		homeGap := homeCoverageGap(home)
		start := len(out)
		representative := start
		order := slices.SortedFunc(maps.Keys(groups), func(a, b login) int {
			// Preserve named-account order followed by residual rows on ID-bearing harnesses.
			if home.Harness != usage.Pi && (a.remote == "") != (b.remote == "") {
				if a.remote == "" {
					return 1
				}
				return -1
			}
			if c := strings.Compare(a.provider, b.provider); c != 0 {
				return c
			}
			return strings.Compare(a.remote, b.remote)
		})
		for _, k := range order {
			provider, remote := k.provider, k.remote
			members := groups[k]
			residual := remote == "" && named[provider]
			key := usage.AccountKey(home.Harness, provider, home.Home, remote)
			if residual {
				key += "#unattributed"
			}
			if len(members) > 0 && remote != "" && members[0].AccountKey != "" {
				key = members[0].AccountKey
			}
			group := home
			group.Key, group.Provider, group.RemoteKey, group.Unattributed = key, provider, remote, residual
			group.OrgKey = ""
			for _, s := range members {
				if s.OrgKey != "" {
					group.OrgKey = s.OrgKey
				}
			}
			group.Sessions = members
			group.LimitObservations = observations[k]
			if len(groups) > 1 && home.Harness != usage.Pi {
				group.Limits = scopedTranscriptLimits(home.Harness, observations[k], now)
			}
			group.CoveragePartial = homeGap || slices.ContainsFunc(members, sessionCoverageGap)
			if home.Harness == usage.Pi {
				group.Kind = usage.KindUnknown
				group.KindSource = usage.KindSourceUnknown
			}
			group.Files, group.Read, group.Unverified, group.Unresolved, group.Skipped = 0, 0, 0, 0, 0
			group.Listed, group.Unlisted, group.ListedIDs, group.Detail = false, false, nil, ""
			if home.Harness != usage.Pi && remote == "" {
				representative = len(out)
			}
			out = append(out, group)
		}
		// Put all physical counters on one row. If the only gap is an
		// unresolved price, choose a group already affected by that gap.
		if !homeGap && home.Unresolved > 0 {
			for i := start; i < len(out); i++ {
				if out[i].CoveragePartial {
					representative = i
					break
				}
			}
		}
		a := &out[representative]
		a.Listed, a.Unlisted, a.ListedIDs, a.Detail = home.Listed, home.Unlisted, home.ListedIDs, home.Detail
		a.Files, a.Read, a.Unverified, a.Unresolved, a.Skipped = home.Files, home.Read, home.Unverified, home.Unresolved, home.Skipped
	}
	return out
}

// A split home can supply only observations owned by this group. Reports
// produced before scoped observations existed still get a safe diagnostic.
func scopedTranscriptLimits(harness string, observations []usage.LimitObservation, now time.Time) []usage.Limit {
	// Choose the newest reading before hiding clears and expired values:
	// a hidden new reading still supersedes the previous visible one.
	type capability struct{ kind, bucket, name string }
	latest := map[capability]usage.LimitObservation{}
	var order []capability
	for _, obs := range observations {
		l := obs.Limit
		k := capability{kind: l.Kind, bucket: l.Bucket}
		if l.Kind == "unknown" {
			k.name = l.Name
		}
		prior, ok := latest[k]
		if !ok {
			order = append(order, k)
		}
		if !ok || l.AsOf.After(prior.Limit.AsOf) || l.AsOf.Equal(prior.Limit.AsOf) && obs.Cleared {
			latest[k] = obs
		}
	}
	var limits []usage.Limit
	for _, k := range order {
		obs := latest[k]
		l := obs.Limit
		if obs.Cleared || l.Kind == "reached" && l.ResetsAt != nil && !l.ResetsAt.After(now) {
			continue
		}
		if harness == usage.Claude && l.Kind == "unknown" && l.Source == "none" && l.Reason == usage.ClaudeRelayOff {
			continue // supplied below when there is no rejection
		}
		limits = append(limits, l)
	}
	if len(limits) == 0 {
		switch harness {
		case usage.Claude:
			limits = append(limits, usage.Limit{Kind: "unknown", Source: "none", Reason: usage.ClaudeRelayOff})
		case usage.Codex:
			limits = append(limits, usage.Limit{Kind: "unknown", Name: "windows", Source: "rollout", Reason: usage.CodexNoRateLimitReport})
		}
	}
	return limits
}

// sameHomePath only resolves configured absolute aliases. It never
// compares directory basenames or invents a home relationship.
func sameHomePath(a, b string) bool {
	if a == b {
		return true
	}
	if a == "" || b == "" || !filepath.IsAbs(a) || !filepath.IsAbs(b) {
		return false
	}
	resolvedA, errA := filepath.EvalSymlinks(a)
	resolvedB, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && resolvedA == resolvedB
}

func sameTranscriptPath(a, b string) bool {
	if a == b {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	resolvedA, errA := filepath.EvalSymlinks(a)
	resolvedB, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && resolvedA == resolvedB
}

func futureResetObservation(r facts.Result, now, latest time.Time) bool {
	if latest.IsZero() || latest.After(now) {
		return false
	}
	for _, f := range r.Windows {
		if f.Evidence.ObservedAt.Equal(latest) {
			if reset, ok := f.Value.ResetsAt.Get(); ok && reset.After(now) {
				return true
			}
		}
	}
	return false
}

func joinStatuslineQuotas(accounts []usage.Account, r facts.Result) facts.Result {
	r.Windows = slices.Clone(r.Windows)
	for i := range r.Windows {
		w := &r.Windows[i]
		joinStatuslineLogin(accounts, &w.Account, w.Evidence.ObservedAt)
	}
	r.EmptyReports = slices.Clone(r.EmptyReports)
	for i := range r.EmptyReports {
		f := &r.EmptyReports[i]
		ownEmptyRun(f, joinStatuslineLogin(accounts, &f.Account, f.Evidence.ObservedAt))
	}
	return r
}

// joinStatuslineLogin names the login that owned the transcript at the
// observation. It returns when that login started there, zero if unproved.
func joinStatuslineLogin(accounts []usage.Account, acct *facts.Account, observed time.Time) time.Time {
	var latest time.Time
	if acct.Provider != facts.ProviderClaude || acct.TranscriptPath == "" {
		return latest
	}
	var remote, org string
	for _, a := range accounts {
		if a.Harness != usage.Claude || a.RemoteKey == "" || !sameHomePath(a.Home, acct.Home) {
			continue
		}
		for _, s := range a.Sessions {
			if !sameTranscriptPath(s.FilePath, acct.TranscriptPath) {
				continue
			}
			for _, m := range s.IdentityMarks {
				if m.At.IsZero() || m.At.After(observed) || m.At.Before(latest) {
					continue
				}
				remote, org, latest = m.RemoteKey, m.OrgKey, m.At
			}
		}
	}
	if !latest.IsZero() {
		acct.Remote, acct.Org = remote, org
	}
	return latest
}

// ownEmptyRun keeps a login from inheriting a run that began before its
// login: only the newest report is proved to be its own.
func ownEmptyRun(f *facts.Fact[facts.EmptyReport], login time.Time) {
	if f.Value.Since.Before(login) {
		f.Value.Since = f.Evidence.ObservedAt
	}
}

func mergeAccountHomes(in []usage.Account, now time.Time) []usage.Account {
	var out []usage.Account
	index := map[string]int{}
	for _, a := range in {
		a.Homes = append([]string(nil), a.Homes...)
		a.Sessions = append([]usage.Session(nil), a.Sessions...)
		k := ""
		if a.RemoteKey != "" {
			k = a.Harness + "\x00" + a.Provider + "\x00" + a.RemoteKey
		} else if a.Home != "" && !a.Unattributed {
			k = a.Harness + "\x00home\x00" + a.Key
		}
		i, exists := index[k]
		if k == "" || !exists {
			out = append(out, a)
			if k != "" {
				index[k] = len(out) - 1
			}
			continue
		}
		b := &out[i]
		b.Homes = appendHome(b.Homes, a.Home)
		b.Sessions = append(b.Sessions, a.Sessions...)
		b.LimitObservations = append(slices.Clip(transcriptReadings(*b)), transcriptReadings(a)...)
		b.Limits = scopedTranscriptLimits(b.Harness, b.LimitObservations, now)
		b.CoveragePartial = b.CoveragePartial || a.CoveragePartial
		b.Files += a.Files
		b.Read += a.Read
		b.Unverified += a.Unverified
		b.Unresolved += a.Unresolved
		b.Skipped += a.Skipped
		b.Active = b.Active || a.Active
		b.Unlisted = b.Unlisted || a.Unlisted
		b.Listed = b.Listed || a.Listed
		for _, id := range a.ListedIDs {
			if !slices.Contains(b.ListedIDs, id) {
				b.ListedIDs = append(b.ListedIDs, id)
			}
		}
		if b.Detail == "" {
			b.Detail = a.Detail
		}
	}
	return out
}

// Older in-process reports can supply display limits without observations.
// A split legacy home has already dropped any ambiguously owned values.
func transcriptReadings(a usage.Account) []usage.LimitObservation {
	if len(a.LimitObservations) != 0 {
		return a.LimitObservations
	}
	var readings []usage.LimitObservation
	for _, l := range a.Limits {
		readings = append(readings, usage.LimitObservation{Provider: a.Provider, RemoteKey: a.RemoteKey, Limit: l})
	}
	return readings
}

func appendHome(homes []string, home string) []string {
	if home != "" && !slices.Contains(homes, home) {
		return append(homes, home)
	}
	return homes
}

func addUnmatchedLoginHomes(accounts []usage.Account, r facts.Result, now time.Time) []usage.Account {
	live := func(observed time.Time, resetAt facts.Field[time.Time]) bool {
		reset, hasReset := resetAt.Get()
		return !observed.After(now) && (now.Sub(observed) <= LimitsStaleAfter || hasReset && reset.After(now))
	}
	for _, f := range r.Windows {
		if f.Account.Remote == "" || !live(f.Evidence.ObservedAt, f.Value.ResetsAt) {
			continue
		}
		accounts = addUnmatchedAccount(accounts, f.Account)
	}
	for _, f := range r.Money {
		if f.Account.Remote == "" || !live(f.Evidence.ObservedAt, f.Value.ResetsAt) {
			continue
		}
		accounts = addUnmatchedAccount(accounts, f.Account)
	}
	return accounts
}

func addUnmatchedAccount(accounts []usage.Account, acct facts.Account) []usage.Account {
	harness := acct.Provider
	for i := range accounts {
		a := &accounts[i]
		if a.Harness != harness || a.RemoteKey != acct.Remote {
			continue
		}
		if slices.ContainsFunc(accountHomes(*a), func(h string) bool { return sameHomePath(h, acct.Home) }) {
			return accounts
		}
		if a.Provider == usage.ProviderForHarness(harness) || a.Provider == harness {
			a.Homes = appendHome(a.Homes, acct.Home)
			return accounts
		}
	}
	a := usage.Account{Key: usage.AccountKey(harness, "", acct.Home, acct.Remote), Harness: harness, Provider: usage.ProviderForHarness(harness),
		Home: acct.Home, Homes: []string{acct.Home}, RemoteKey: acct.Remote,
		OrgKey: acct.Org, Kind: usage.KindUnknown, KindSource: usage.KindSourceUnknown}
	return append(accounts, a)
}

func applyIdentity(a *usage.Account, r facts.Result, ambiguous map[[2]string]bool) {
	a.Active = false
	a.ActiveHomes = nil
	if a.KindSource == "" {
		a.KindSource = usage.KindSourceUnknown
	}
	if a.Kind == "" {
		a.Kind = usage.KindUnknown
	}
	found := false
	var latest time.Time
	for _, home := range accountHomes(*a) {
		sharedOrg := a.Harness == usage.Claude && ambiguous[[2]string{usage.CanonicalHome(home), a.OrgKey}]
		for _, f := range factsForHome(r, a.Harness, home).Identities {
			if a.Harness == usage.Claude {
				if a.RemoteKey != "" {
					if a.OrgKey == "" || f.Account.Org != a.OrgKey || f.Account.Remote != "" || sharedOrg {
						continue
					}
				}
			} else if a.RemoteKey != "" {
				if f.Account.Remote != a.RemoteKey {
					continue
				}
			} else if a.OrgKey != "" {
				if f.Account.Org != a.OrgKey || f.Account.Remote != "" {
					continue
				}
			} else {
				if f.Account.Remote != "" || f.Account.Org != "" {
					continue
				}
			}
			if a.RemoteKey != "" && found && f.Evidence.ObservedAt.Before(latest) {
				continue
			}
			latest = f.Evidence.ObservedAt
			value := f.Value
			switch a.Harness {
			case usage.Codex:
				typ, _ := value.Type.Get()
				switch typ {
				case "chatgpt":
					a.Kind = usage.KindSubscription
				case "apiKey", "api_key":
					a.Kind = usage.KindMetered
				default:
					a.Kind = usage.KindUnknown
				}
			case usage.Claude:
				a.Kind = usage.AccountKind(value.Kind)
			default:
				continue
			}
			if a.KindSource != usage.KindSourceDeclared || a.KindSource == "" {
				a.KindSource = usage.KindSourceHarness
			}
			if a.Kind != usage.KindSubscription && a.Kind != usage.KindMetered {
				a.Kind = usage.KindUnknown
			}
			if a.OrgKey == "" {
				a.OrgKey = f.Account.Org
			}
			if plan, present := value.Plan.Get(); present {
				a.Plan = plan
			}
			if f.Evidence.ObservedAt.After(a.LastIdentityAt) {
				a.LastIdentityAt = f.Evidence.ObservedAt
			}
			found = true

		}
	}
	if !found && a.KindSource != usage.KindSourceDeclared {
		a.KindSource = usage.KindSourceUnknown
		a.Kind = usage.KindUnknown
	}
}

func factsForHome(r facts.Result, provider, home string) facts.Result {
	var out facts.Result
	for _, f := range r.Windows {
		if f.Account.Provider == provider && sameHomePath(f.Account.Home, home) {
			out.Windows = append(out.Windows, f)
		}
	}
	for _, f := range r.Money {
		if f.Account.Provider == provider && sameHomePath(f.Account.Home, home) {
			out.Money = append(out.Money, f)
		}
	}
	for _, f := range r.Buckets {
		if f.Account.Provider == provider && sameHomePath(f.Account.Home, home) {
			out.Buckets = append(out.Buckets, f)
		}
	}
	for _, f := range r.Identities {
		if f.Account.Provider == provider && sameHomePath(f.Account.Home, home) {
			out.Identities = append(out.Identities, f)
		}
	}
	for _, f := range r.Failures {
		if f.Account.Provider == provider && sameHomePath(f.Account.Home, home) {
			out.Failures = append(out.Failures, f)
		}
	}
	for _, f := range r.EmptyReports {
		if f.Account.Provider == provider && sameHomePath(f.Account.Home, home) {
			out.EmptyReports = append(out.EmptyReports, f)
		}
	}
	return out
}

func accountHomes(a usage.Account) []string {
	homes := []string{a.Home}
	for _, home := range a.Homes {
		homes = appendHome(homes, home)
	}
	return homes
}

type accountObservation struct {
	at     time.Time
	atAuth bool
}

func newerAccountObservation(candidate, prior accountObservation) bool {
	return candidate.at.After(prior.at) || candidate.at.Equal(prior.at) && candidate.atAuth && !prior.atAuth
}

// Organization-only auth can describe a named Claude login only if its
// organization identifies a single observed owner in that home.
func ambiguousClaudeOrganizations(accounts []usage.Account) map[[2]string]bool {
	seen := map[[2]string]string{}
	ambiguous := map[[2]string]bool{}
	for _, a := range accounts {
		if a.Harness != usage.Claude || a.RemoteKey == "" || a.OrgKey == "" {
			continue
		}
		for _, home := range accountHomes(a) {
			k := [2]string{usage.CanonicalHome(home), a.OrgKey}
			if previous := seen[k]; previous != "" && previous != a.RemoteKey {
				ambiguous[k] = true
			}
			seen[k] = a.RemoteKey
		}
	}
	return ambiguous
}

// The latest auth or transcript identity names the active account in each
// home. Organization-only auth cannot choose between logins in the same
// organization, so it never activates either in that ambiguous case.
// Any older accounts remain available with their own reads and quota.
func resolveActiveHomes(accounts []usage.Account, r facts.Result, ambiguous map[[2]string]bool) {
	winners := map[string]accountObservation{}
	observations := make([]map[string]accountObservation, len(accounts))
	for i, a := range accounts {
		observations[i] = map[string]accountObservation{}
		if a.Unattributed {
			continue
		}
		for _, home := range accountHomes(a) {
			sharedOrg := a.Harness == usage.Claude && ambiguous[[2]string{usage.CanonicalHome(home), a.OrgKey}]
			latest := accountObservation{}
			accept := func(candidate accountObservation) {
				if candidate.at.IsZero() {
					return
				}
				if newerAccountObservation(candidate, latest) {
					latest = candidate
					observations[i][home] = candidate
				}
			}
			homeClaude := a.Harness == usage.Claude && a.RemoteKey == ""
			if homeClaude {
				accept(accountObservation{at: a.LastIdentityAt, atAuth: true})
			}
			sameIdentity := func(f facts.Account) bool {
				if homeClaude {
					return false
				}
				if a.RemoteKey == "" {
					return a.Home == home && a.Provider == usage.ProviderForHarness(a.Harness) && f.Remote == "" && f.Org == ""
				}
				if f.Remote != "" {
					return f.Remote == a.RemoteKey
				}
				return a.Harness == usage.Claude && a.OrgKey != "" && f.Org == a.OrgKey
			}
			for _, f := range factsForHome(r, a.Harness, home).Identities {
				if sharedOrg && f.Account.Org == a.OrgKey && f.Account.Remote == "" {
					continue
				}
				if sameIdentity(f.Account) {
					accept(accountObservation{at: f.Evidence.ObservedAt, atAuth: true})
				}
			}
			for _, s := range a.Sessions {
				if !sessionInHome(s.FilePath, home) {
					continue
				}
				for _, mark := range s.IdentityMarks {
					if mark.RemoteKey == a.RemoteKey {
						accept(accountObservation{at: mark.At})
					}
				}
			}
			key := a.Harness + "\x00" + home
			if newerAccountObservation(latest, winners[key]) {
				winners[key] = latest
			}
		}
	}
	for i := range accounts {
		a := &accounts[i]
		for home, observation := range observations[i] {
			if observation.at.After(a.LastIdentityAt) {
				a.LastIdentityAt = observation.at
			}
			if observation == winners[a.Harness+"\x00"+home] {
				a.ActiveHomes = appendHome(a.ActiveHomes, home)
			}
		}
		slices.Sort(a.ActiveHomes)
		a.Active = len(a.ActiveHomes) > 0
	}
}

func sessionInHome(path, home string) bool {
	if path == "" || home == "" || !filepath.IsAbs(path) || !filepath.IsAbs(home) {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	rel, err := filepath.Rel(home, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func applyDeclarations(labelKey []byte, rep *usage.Report) {
	if len(rep.Declared) == 0 {
		return
	}
	owners := map[string]string{}
	for _, a := range rep.Accounts {
		if a.RemoteKey == "" {
			continue
		}
		for _, home := range accountHomes(a) {
			key := usage.AccountKey(a.Harness, a.Provider, home, "")
			if prior, ok := owners[key]; ok && prior != a.RemoteKey {
				owners[key] = ""
			} else {
				owners[key] = a.RemoteKey
			}
		}
	}
	for i := range rep.Accounts {
		a := &rep.Accounts[i]
		if a.Provider == "" {
			continue
		}
		if a.Unattributed {
			continue
		}
		var keys []string
		// A merged login can have more than one home declaration. Inherit
		// only a unique setting; a remote-specific declaration still wins.
		var inherited usage.AccountConfig
		kindConflict, labelConflict := false, false
		for _, home := range accountHomes(*a) {
			if home == "" {
				continue
			}
			key := usage.AccountKey(a.Harness, a.Provider, home, "")
			if a.RemoteKey != "" && owners[key] != a.RemoteKey {
				continue
			}
			for _, declarationKey := range []string{key, AccountHomeAlias(labelKey, a.Provider, home)} {
				cfg := rep.Declared[declarationKey]
				if cfg.Kind != "" {
					kindConflict = kindConflict || inherited.Kind != "" && inherited.Kind != cfg.Kind
					inherited.Kind = cfg.Kind
				}
				if cfg.Label != "" {
					labelConflict = labelConflict || inherited.Label != "" && inherited.Label != cfg.Label
					inherited.Label = cfg.Label
				}
			}
		}
		if !kindConflict && inherited.Kind != "" {
			a.Kind, a.KindSource = inherited.Kind, usage.KindSourceDeclared
		}
		if !labelConflict && inherited.Label != "" {
			a.Label = inherited.Label
		}
		if a.RemoteKey != "" {
			keys = append(keys, usage.AccountKey(a.Harness, a.Provider, a.Home, a.RemoteKey))
			if len(a.RemoteKey) > 8 {
				keys = append(keys, a.Provider+":"+a.RemoteKey)
			}
		}
		for _, key := range keys {
			cfg, ok := rep.Declared[key]
			if !ok {
				continue
			}
			if cfg.Kind != "" {
				a.Kind = cfg.Kind
				a.KindSource = usage.KindSourceDeclared
			}
			if cfg.Label != "" {
				a.Label = cfg.Label
			}
		}
	}
}

// mergeRolloutLimits keeps observations of the same capability and bucket
// ordered by their own time: an unreported app-server balance replaces only
// an older balance of its own bucket. A newer bucket reading can clear an earlier
// rollout reached state even when it reports no reached limit.
func mergeRolloutLimits(out, rollout []usage.Limit, buckets []facts.Fact[facts.Bucket]) []usage.Limit {
	for _, l := range rollout {
		if l.Kind != "credits" && l.Kind != "reached" {
			continue
		}
		i := slices.IndexFunc(out, func(other usage.Limit) bool {
			kind := other.Kind
			if kind == "unknown" && other.Name == "credits" {
				kind = "credits"
			}
			return kind == l.Kind && other.Bucket == l.Bucket
		})
		if i >= 0 {
			if l.AsOf.After(out[i].AsOf) {
				out[i] = l
			}
			continue
		}
		if l.Kind == "reached" && slices.ContainsFunc(buckets, func(b facts.Fact[facts.Bucket]) bool {
			return bucketName(b.Value.LimitID) == l.Bucket && !l.AsOf.After(b.Evidence.ObservedAt)
		}) {
			continue
		}
		out = append(out, l)
	}
	return out
}

// bucketName is a limit's bucket when it is not Codex's main one.
func bucketName(limitID string) string {
	if limitID == "codex" {
		return ""
	}
	return limitID
}
