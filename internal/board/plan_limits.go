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
func WithPlanLimits(rep usage.Report, r facts.Result, now time.Time) usage.Report {
	out := rep
	soleOwners := map[string]string{}
	for _, a := range rep.Accounts {
		if a.Harness == usage.Claude && !a.Unlisted && a.Skipped == 0 {
			soleOwners[a.Home] = a.SoleClaudeOwner
		}
	}
	out.Accounts = splitSessionAccounts(append([]usage.Account{}, rep.Accounts...))
	r = joinStatuslineQuotas(out.Accounts, r)
	out.Accounts = mergeAccountHomes(out.Accounts)
	for i := range out.Accounts {
		a := &out.Accounts[i]
		quotaRemote, quotaOrg := a.RemoteKey, a.OrgKey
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
		accountFacts := r
		if provider == usage.Claude && a.RemoteKey == "" {
			accountFacts, a.LastIdentityAt = claudeHomeFacts(r, a.Home, now)
			a.OrgKey, a.Plan = "", ""
		}
		applyIdentity(a, accountFacts)
		planHome := selectedPlanHome(*a, r)
		a.Limits = planLimitsForAccount(a.Limits, accountFacts, provider, quotaRemote, quotaOrg, planHome, now)
		if provider == usage.Claude && a.RemoteKey != "" {
			if a.Kind == usage.KindUnknown {
				applyHomeLogin(a, r, now, soleOwners)
			}
			if hasCurrentClaudeWindow(accountFacts, planHome, a.RemoteKey, now) {
				if a.Kind != usage.KindSubscription {
					a.Plan = ""
				}
				a.Kind, a.KindSource = usage.KindSubscription, usage.KindSourceStatusline
			}
		}
	}
	out.Accounts = addUnmatchedLoginHomes(out.Accounts, r, now)
	applyDeclarations(&out)
	resolveActiveHomes(out.Accounts, r)
	return out
}

// A rolling status-line window is subscription evidence only for the owner
// joined to its transcript at the observation time.
func hasCurrentClaudeWindow(r facts.Result, home, remote string, now time.Time) bool {
	for _, f := range r.Windows {
		if f.Account.Provider != usage.Claude || f.Account.Remote != remote || !sameHomePath(f.Account.Home, home) ||
			f.Evidence.Source != "claude-statusline" || f.Value.Reported != facts.Present || f.Value.UsedPercent.Presence != facts.Present ||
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
	local.Failures = append(local.Failures, r.ForHome("", "").Failures...)
	return local, at
}

func selectedPlanHome(a usage.Account, r facts.Result) string {
	if a.RemoteKey == "" {
		return a.Home
	}
	chosen := a.Home
	var latest time.Time
	for _, home := range accountHomes(a) {
		selectedHome := home
		var observed time.Time
		found := false
		accept := func(f facts.Account, at time.Time) {
			if f.Remote == a.RemoteKey && at.After(observed) {
				observed, found = at, true
				selectedHome = f.Home
			}
		}
		for _, f := range r.Windows {
			if f.Account.Provider == a.Harness && sameHomePath(home, f.Account.Home) {
				accept(f.Account, f.Evidence.ObservedAt)
			}
		}
		for _, f := range r.Money {
			if f.Account.Provider == a.Harness && sameHomePath(home, f.Account.Home) {
				accept(f.Account, f.Evidence.ObservedAt)
			}
		}
		if found && (chosen == "" || observed.After(latest)) {
			chosen, latest = selectedHome, observed
		}
	}
	return chosen
}

func planLimitsForAccount(rollout []usage.Limit, r facts.Result, provider, remote, org, home string, now time.Time) []usage.Limit {
	all := factsForHome(r, provider, home)
	globalFailures := r.ForHome("", "").Failures
	selected := facts.Result{Failures: all.Failures}
	matches := func(a facts.Account) bool { return true }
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
	r = facts.Result{Failures: globalFailures}
	f := selected
	as := facts.Assess(selected, provider, home, now, LimitsStaleAfter)
	if as.Status == facts.StatusStale && futureResetObservation(selected, now, as.ObservedAt) {
		as.Status = facts.StatusFresh
		if as.Failure != nil {
			as.Status = facts.StatusPartial
		}
	}
	failure := as.Failure
	if failure == nil {
		// A failure of the collection itself names no provider and
		// concerns every home.
		for _, x := range r.ForHome("", "").Failures {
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
			Reason: "plan facts not read (" + failure.Detail + ")",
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
			Reason: "plan facts not read (" + failure.Detail + ")",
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
		l.Reason = "last app-server read failed (" + failure.Detail + ")"
		out = append(out, l)
	}
	return out
}

func splitSessionAccounts(in []usage.Account) []usage.Account {
	var out []usage.Account
	for _, home := range in {
		if len(home.Sessions) == 0 {
			if home.Provider == "" {
				home.Provider = usage.ProviderForHarness(home.Harness)
			}
			if home.Home != "" {
				home.Key = usage.AccountKey(home.Harness, home.Provider, home.Home, home.RemoteKey)
			}
			out = append(out, home)
			continue
		}
		start := len(out)
		listed, listedIDs, unlisted, detail := home.Listed, home.ListedIDs, home.Unlisted, home.Detail
		if home.Harness == usage.Pi {
			groups := map[string][]usage.Session{}
			identified := map[string]bool{}
			for _, s := range home.Sessions {
				if s.Provider == "" {
					s.Provider = usage.Pi
				}
				group := s.Provider + "\x00" + s.RemoteKey
				groups[group] = append(groups[group], s)
				if s.RemoteKey != "" {
					identified[s.Provider] = true
				}
			}
			for i, id := range slices.Sorted(maps.Keys(groups)) {
				members := groups[id]
				provider, remoteKey := members[0].Provider, members[0].RemoteKey
				key := usage.AccountKey(home.Harness, provider, home.Home, remoteKey)
				residual := remoteKey == "" && identified[provider]
				if residual {
					key += "#unattributed"
				}
				group := usage.Account{
					Key: key, Harness: home.Harness, Home: home.Home, Provider: provider, RemoteKey: remoteKey, Unattributed: residual,
					Sessions: members, Kind: usage.KindUnknown, KindSource: usage.KindSourceUnknown,
					Limits: slices.Clone(home.Limits),
				}
				if i == 0 {
					group.Files, group.Read = home.Files, home.Read
					group.Unverified, group.Unresolved, group.Skipped = home.Unverified, home.Unresolved, home.Skipped
					group.Listed, group.ListedIDs, group.Unlisted, group.Detail = home.Listed, home.ListedIDs, home.Unlisted, home.Detail
				}
				out = append(out, group)
			}
			continue
		}
		groups := map[string][]usage.Session{}
		var leftover []usage.Session
		counted := 0
		for _, s := range home.Sessions {
			if s.Counted() {
				counted++
			}
			if s.RemoteKey != "" {
				groups[s.Provider+"\x00"+s.RemoteKey] = append(groups[s.Provider+"\x00"+s.RemoteKey], s)
			} else {
				leftover = append(leftover, s)
			}
		}
		groupedFiles := 0
		for _, key := range slices.Sorted(maps.Keys(groups)) {
			members := groups[key]
			group := home
			// A dependent identity projection is never a second transcript
			// listing: counted files and their seat IDs stay out of summaries.
			group.Files, group.Read = 0, 0
			group.Unverified, group.Unresolved, group.Skipped = 0, 0, 0
			group.Unlisted, group.Listed, group.Detail = false, false, ""
			group.ListedIDs = nil
			group.Sessions = members
			group.Provider = members[0].Provider
			if group.Provider == "" {
				group.Provider = usage.ProviderForHarness(group.Harness)
			}
			group.RemoteKey = members[0].RemoteKey
			group.OrgKey = ""
			for _, s := range members {
				// Keep the whole transcript timeline on every split part: quota
				// joins choose the newest mark at their own observation time.
				// Spend remains owned by this part's session identity.
				if s.OrgKey != "" {
					group.OrgKey = s.OrgKey
				}
			}
			group.Key = members[0].AccountKey
			if group.Key == "" {
				group.Key = usage.AccountKey(home.Harness, group.Provider, home.Home, group.RemoteKey)
			}
			out = append(out, group)
			for _, s := range members {
				if s.Counted() {
					groupedFiles++
				}
			}
		}
		if len(groups) == 0 {
			home.Provider = usage.ProviderForHarness(home.Harness)
			home.Key = usage.AccountKey(home.Harness, home.Provider, home.Home, "")
			home.Unattributed = false
			out = append(out, home)
			continue
		}
		// R has already kept unattributed spend in its remaining sessions.
		// Only unread/coverage diagnostics can justify counting file work
		// again; a named/unnamed split of one fully read file does not.
		uncountedHome := home.Read < home.Files || home.Unverified > 0 || home.Unresolved > 0 || home.Skipped > 0 || home.Unlisted
		residual := len(leftover) != 0 || groupedFiles != counted || uncountedHome
		if residual {
			home.Sessions = leftover
			home.RemoteKey, home.OrgKey = "", ""
			home.Provider = usage.ProviderForHarness(home.Harness)
			home.Key = usage.AccountKey(home.Harness, home.Provider, home.Home, "") + "#unattributed"
			home.Unattributed = true
			home.ListedIDs = nil
			home.Listed = false
			home.Detail = ""
			if !uncountedHome {
				home.Files = max(0, home.Files-groupedFiles)
				home.Read = max(0, home.Read-groupedFiles)
			}
			out = append(out, home)
		}
		// The residual, when present, retains this physical listing;
		// otherwise the first identity projection carries it alone.
		representative := &out[start]
		if residual {
			representative = &out[len(out)-1]
		}
		representative.Listed = listed
		representative.ListedIDs = append([]string(nil), listedIDs...)
		representative.Unlisted = unlisted
		representative.Detail = detail
	}
	return out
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
	r.Windows = append([]facts.Fact[facts.Window](nil), r.Windows...)
	for i := range r.Windows {
		w := &r.Windows[i]
		if w.Account.Provider != facts.ProviderClaude || w.Account.TranscriptPath == "" {
			continue
		}
		var latest time.Time
		var remote, org string
		for _, a := range accounts {
			if a.Harness != usage.Claude || a.RemoteKey == "" || !sameHomePath(a.Home, w.Account.Home) {
				continue
			}
			for _, s := range a.Sessions {
				if !sameTranscriptPath(s.FilePath, w.Account.TranscriptPath) {
					continue
				}
				for _, m := range s.IdentityMarks {
					if m.At.IsZero() || m.At.After(w.Evidence.ObservedAt) || m.At.Before(latest) {
						continue
					}
					remote, org, latest = m.RemoteKey, m.OrgKey, m.At
				}
			}
		}
		if !latest.IsZero() {
			w.Account.Remote = remote
			w.Account.Org = org
		}
	}
	return r
}

func mergeAccountHomes(in []usage.Account) []usage.Account {
	var out []usage.Account
	index := map[string]int{}
	for _, a := range in {
		a.Homes = append([]string(nil), a.Homes...)
		a.Sessions = append([]usage.Session(nil), a.Sessions...)
		k := ""
		if a.RemoteKey != "" {
			k = a.Provider + "\x00" + a.RemoteKey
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
		accounts = addUnmatchedAccount(accounts, r, f.Account, now)
	}
	for _, f := range r.Money {
		if f.Account.Remote == "" || !live(f.Evidence.ObservedAt, f.Value.ResetsAt) {
			continue
		}
		accounts = addUnmatchedAccount(accounts, r, f.Account, now)
	}
	return accounts
}

func addUnmatchedAccount(accounts []usage.Account, r facts.Result, acct facts.Account, now time.Time) []usage.Account {
	harness := acct.Provider
	if slices.ContainsFunc(accounts, func(a usage.Account) bool {
		return a.Harness == harness && a.RemoteKey == acct.Remote
	}) {
		return accounts
	}
	a := usage.Account{Key: usage.AccountKey(harness, "", acct.Home, acct.Remote), Harness: harness, Provider: usage.ProviderForHarness(harness),
		Home: acct.Home, Homes: []string{acct.Home}, RemoteKey: acct.Remote,
		OrgKey: acct.Org, Kind: usage.KindUnknown, KindSource: usage.KindSourceUnknown}
	applyIdentity(&a, r)
	a.Limits = planLimitsForAccount(nil, r, acct.Provider, acct.Remote, acct.Org, acct.Home, now)
	return append(accounts, a)
}

func applyIdentity(a *usage.Account, r facts.Result) {
	a.Active = false
	a.ActiveHomes = nil
	if a.KindSource == "" {
		a.KindSource = usage.KindSourceUnknown
	}
	if a.Kind == "" {
		a.Kind = usage.KindUnknown
	}
	found := false
	for _, home := range accountHomes(*a) {
		for _, f := range factsForHome(r, a.Harness, home).Identities {
			if a.Harness == usage.Claude {
				if a.RemoteKey != "" {
					if a.OrgKey == "" || f.Account.Org != a.OrgKey || f.Account.Remote != "" {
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
			if a.RemoteKey == "" && a.Harness == usage.Codex {
				a.RemoteKey = f.Account.Remote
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

// The latest auth or transcript identity names the active account in each
// home. Organization-only auth cannot choose between logins in the same
// organization, so it never activates either in that ambiguous case.
// Any older accounts remain available with their own reads and quota.
func resolveActiveHomes(accounts []usage.Account, r facts.Result) {
	ambiguousOrgs := map[string]bool{}
	seenOrgs := map[string]string{}
	for _, a := range accounts {
		if a.RemoteKey == "" || a.OrgKey == "" {
			continue
		}
		for _, home := range accountHomes(a) {
			for _, f := range factsForHome(r, a.Harness, home).Identities {
				if f.Account.Remote == "" && f.Account.Org == a.OrgKey {
					key := a.Harness + "\x00" + home + "\x00" + f.Account.Org
					if prior, found := seenOrgs[key]; found && prior != a.RemoteKey {
						ambiguousOrgs[key] = true
					}
					seenOrgs[key] = a.RemoteKey
				}
			}
		}
	}
	winners := map[string]accountObservation{}
	observations := make([]map[string]accountObservation, len(accounts))
	for i, a := range accounts {
		observations[i] = map[string]accountObservation{}
		if a.Unattributed {
			continue
		}
		for _, home := range accountHomes(a) {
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
					return a.Home == home && f.Remote == "" && f.Org == ""
				}
				if f.Remote != "" {
					return f.Remote == a.RemoteKey
				}
				return a.Harness == usage.Claude && a.OrgKey != "" && f.Org == a.OrgKey
			}
			for _, f := range factsForHome(r, a.Harness, home).Identities {
				if ambiguousOrgs[a.Harness+"\x00"+home+"\x00"+f.Account.Org] && f.Account.Remote == "" {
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

func applyDeclarations(rep *usage.Report) {
	for i := range rep.Accounts {
		a := &rep.Accounts[i]
		if a.Provider == "" {
			continue
		}
		home := a.Home
		var keys []string
		if home != "" && !a.Unattributed {
			keys = append(keys, usage.AccountKey(a.Harness, a.Provider, home, ""))
		}
		if a.RemoteKey != "" {
			keys = append(keys, usage.AccountKey(a.Harness, a.Provider, home, a.RemoteKey))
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
