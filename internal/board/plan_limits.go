package board

import (
	"slices"
	"sort"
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
	out.Accounts = append([]usage.Account{}, rep.Accounts...)
	r = joinStatuslineQuotas(out.Accounts, r)
	out.Accounts = mergeAccountHomes(out.Accounts)
	for i := range out.Accounts {
		a := &out.Accounts[i]
		quotaRemote, quotaOrg := a.RemoteKey, a.OrgKey
		if a.Provider == "" {
			a.Provider = a.Harness
		}
		provider := a.Harness
		if provider != usage.Codex && provider != usage.Claude {
			continue
		}
		applyIdentity(a, r, now)
		a.Limits = planLimitsForAccount(a.Limits, r, provider, quotaRemote, quotaOrg, selectedPlanHome(*a, r), now)
	}
	out.Accounts = addUnmatchedLoginHomes(out.Accounts, r, now)
	applyDeclarations(&out)
	return out
}

func selectedPlanHome(a usage.Account, r facts.Result) string {
	if a.RemoteKey == "" {
		return a.Home
	}
	chosen := a.Home
	var latest time.Time
	for _, home := range accountHomes(a) {
		var observed time.Time
		found := false
		for _, f := range r.ForHome(a.Harness, home).Windows {
			if f.Account.Remote == a.RemoteKey && f.Evidence.ObservedAt.After(observed) {
				observed, found = f.Evidence.ObservedAt, true
			}
		}
		for _, f := range r.ForHome(a.Harness, home).Money {
			if f.Account.Remote == a.RemoteKey && f.Evidence.ObservedAt.After(observed) {
				observed, found = f.Evidence.ObservedAt, true
			}
		}
		if found && (chosen == "" || observed.After(latest)) {
			chosen, latest = home, observed
		}
	}
	return chosen
}

func planLimits(rollout []usage.Limit, r facts.Result, provider, home string, now time.Time) []usage.Limit {
	return planLimitsForAccount(rollout, r, provider, "", "", home, now)
}

func planLimitsForAccount(rollout []usage.Limit, r facts.Result, provider, remote, org, home string, now time.Time) []usage.Limit {
	all := r.ForHome(provider, home)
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

func joinStatuslineQuotas(accounts []usage.Account, r facts.Result) facts.Result {
	r.Windows = append([]facts.Fact[facts.Window](nil), r.Windows...)
	for i := range r.Windows {
		w := &r.Windows[i]
		if w.Account.Provider != facts.ProviderClaude || w.Account.TranscriptPath == "" {
			continue
		}
		duration, ok := w.Value.DurationMinutes.Get()
		if !ok {
			continue
		}
		start := w.Evidence.ObservedAt.Add(-time.Duration(duration) * time.Minute)
		for _, a := range accounts {
			if a.Harness != usage.Claude || a.RemoteKey == "" || a.Home != w.Account.Home {
				continue
			}
			for _, s := range a.Sessions {
				if s.FilePath != w.Account.TranscriptPath {
					continue
				}
				var found *usage.IdentityMark
				for j := range s.IdentityMarks {
					m := s.IdentityMarks[j]
					if !m.At.After(start) {
						found = &m
					}
				}
				if found == nil {
					continue
				}
				w.Account.Remote = s.RemoteKey
				w.Account.Org = found.OrgKey
				if w.Account.Org == "" {
					w.Account.Org = s.OrgKey
				}
				break
			}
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
	for _, f := range r.Windows {
		if f.Account.Remote == "" || now.Sub(f.Evidence.ObservedAt) > LimitsStaleAfter {
			continue
		}
		harness := f.Account.Provider
		if !slices.ContainsFunc(accounts, func(a usage.Account) bool {
			return a.Harness == harness && a.RemoteKey == f.Account.Remote
		}) {
			a := usage.Account{Key: harness + ":" + f.Account.Remote, Harness: harness, Provider: harness,
				Home: f.Account.Home, Homes: []string{f.Account.Home}, RemoteKey: f.Account.Remote,
				Unattributed: true, Kind: usage.KindUnknown, KindSource: usage.KindSourceUnknown}
			a.Limits = planLimitsForAccount(nil, r, f.Account.Provider, f.Account.Remote, f.Account.Org, f.Account.Home, now)
			accounts = append(accounts, a)
		}
	}
	return accounts
}

func applyIdentity(a *usage.Account, r facts.Result, now time.Time) {
	a.Active = a.RemoteKey != ""
	a.ActiveHomes = nil
	if a.KindSource == "" {
		a.KindSource = usage.KindSourceUnknown
	}
	if a.Kind == "" {
		a.Kind = usage.KindUnknown
	}
	found := false
	for _, home := range accountHomes(*a) {
		for _, f := range r.ForHome(a.Harness, home).Identities {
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
			if now.Sub(f.Evidence.ObservedAt) <= LimitsStaleAfter {
				a.Active = true
				a.ActiveHomes = append(a.ActiveHomes, home)
			}
			found = true
		}
	}
	if !found && a.KindSource != usage.KindSourceDeclared {
		a.KindSource = usage.KindSourceUnknown
		a.Kind = usage.KindUnknown
	}
}

func accountHomes(a usage.Account) []string {
	homes := []string{a.Home}
	for _, home := range a.Homes {
		homes = appendHome(homes, home)
	}
	return homes
}

func applyDeclarations(rep *usage.Report) {
	for i := range rep.Accounts {
		a := &rep.Accounts[i]
		for _, key := range []string{a.Provider + ":" + a.RemoteKey[:min(8, len(a.RemoteKey))], a.Provider + ":" + a.RemoteKey, a.Provider + "@" + a.Home} {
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
