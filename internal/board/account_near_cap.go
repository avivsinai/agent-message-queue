package board

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// accountNearCapThreshold is the used share of a cap at which an account
// becomes a floor problem: 90 percent used, 10 percent left.
const accountNearCapThreshold = 90.0

// accountNearCap reports one problem per account whose newest cap or
// seven-day window reading shows 90 percent or more used. A future reset
// keeps that reading current: usage cannot decrease inside its reset period.
// Without a reset, the plan-limits 15-minute freshness bound applies. The
// newest fact for each window or cap decides before the threshold: an older
// 95-percent reading beside a newer 50-percent one raises nothing. It needs
// no mapped worker and no card: the fact is the account's.
func accountNearCap(m Model, now time.Time) []Problem {
	if m.Usage == nil {
		return nil
	}
	var out []Problem
	for _, a := range m.Usage.Accounts {
		active := activeAccount(a)
		legacy := a.Kind == "" && a.RemoteKey == "" && !a.Unattributed && !a.Unlisted
		if !active && !legacy {
			continue
		}
		l := nearCapLimit(a.Limits, now, active)
		if l == nil {
			continue
		}
		resets := ""
		if l.ResetsAt != nil {
			resets = ", resets " + resetTime(*l.ResetsAt, now)
		}
		// The threshold check already proved the cap has a usable reading.
		p, _ := nearCapUsedPercent(l)
		left := nearCapLeftPercent(l, p)
		used, total := capAmount(l.Used), capAmount(l.Cap)
		if used == "" {
			used = shortNumber(p) + "%"
		}
		if total == "" {
			total = "100%"
		}
		out = append(out, Problem{
			Kind: ProblemAccountNearCap, Account: a.Key, unattributed: a.Unattributed,
			ResetsAt: l.ResetsAt,
			Text: fmt.Sprintf("account %s: %s of %s used (%s left)%s",
				accountName(publicAccountUsageKey(m.labelKey, a)), used, total, nearCapLeftText(left), resets),
		})
	}
	return out
}

const capResetDrift = time.Second

// A provider can revise the reported reset by one second within one window.
// Match the original receipt so successive revisions cannot move its deadline.
func nearCapDelivery(delivered map[deliveredEntry]time.Time, want deliveredEntry) deliveredEntry {
	if _, ok := delivered[want]; ok {
		return want
	}
	for prior := range delivered {
		if prior.Session == want.Session && prior.To == want.To && prior.Incident == want.Incident &&
			!prior.ResetsAt.IsZero() && prior.ResetsAt.Sub(want.ResetsAt).Abs() <= capResetDrift {
			return prior
		}
	}
	return want
}

// nearCapLimit picks the account's problem cap, or nil. The freshest fresh
// fact for each cap decides whether that cap passes the threshold.
func nearCapLimit(ls []usage.Limit, now time.Time, active bool) *usage.Limit {
	freshest := make(map[string]*usage.Limit)
	for i := range ls {
		l := &ls[i]
		if (l.Kind != "cap" && (l.Kind != "window" || l.WindowMinutes < 7*24*60)) ||
			(l.Kind == "window" && (!active || l.ResetsAt == nil)) || !capFresh(l, now) {
			continue
		}
		key := l.Name + "\x00" + l.Bucket
		if cur, ok := freshest[key]; !ok || l.AsOf.After(cur.AsOf) {
			freshest[key] = l
		}
	}
	var best *usage.Limit
	for i := range ls {
		l := &ls[i]
		if freshest[l.Name+"\x00"+l.Bucket] != l {
			continue
		}
		p, ok := nearCapUsedPercent(l)
		if !ok || p < accountNearCapThreshold {
			continue
		}
		if best == nil || l.AsOf.After(best.AsOf) {
			best = l
		}
	}
	return best
}

// A rolling weekly plan near-cap warning requires the reset that defines
// it; a no-reset cap alone may use the ordinary freshness duration below.
// capFresh keeps a reset-bearing plan window or cap current until its
// known reset, or a no-reset reading for the plan-limits freshness bound.
func capFresh(l *usage.Limit, now time.Time) bool {
	if l.AsOf.IsZero() || l.AsOf.After(now) {
		return false
	}
	if l.ResetsAt != nil {
		return l.ResetsAt.After(now)
	}
	return now.Sub(l.AsOf) <= LimitsStaleAfter
}

// capUnits parses a cap's exact units as finite decimals.
func capUnits(s string) (float64, bool) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// nearCapUsedPercent is the cap's used share: used over cap when both exact
// unit strings parse as finite decimals and the cap is positive, else the
// reported used percent, else 100 minus the reported remaining percent. A
// cap with no usable reading of any kind has no used share.
func nearCapUsedPercent(l *usage.Limit) (float64, bool) {
	if u, ok := capUnits(l.Used); ok {
		if c, ok := capUnits(l.Cap); ok && c > 0 {
			return u / c * 100, true
		}
	}
	if l.UsedPercent != nil {
		return *l.UsedPercent, true
	}
	if l.RemainingPercent != nil {
		return 100 - *l.RemainingPercent, true
	}
	return 0, false
}

// capAmount prints a finite cap figure with at most one decimal, truncated
// rather than rounded. An empty or invalid figure stays empty.
func capAmount(s string) string {
	value, ok := capUnits(s)
	if !ok {
		return ""
	}
	return shortNumber(value)
}

func shortNumber(value float64) string {
	return strconv.FormatFloat(math.Trunc(value*10)/10, 'f', -1, 64)
}

// nearCapLeftPercent computes the remainder from the same source as the used
// share. In particular 999 of 1000 is exactly 0.1 percent left, rather
// than a subtraction of two rounded floating-point shares.
func nearCapLeftPercent(l *usage.Limit, usedPercent float64) float64 {
	if used, ok := capUnits(l.Used); ok {
		if cap, ok := capUnits(l.Cap); ok && cap > 0 {
			return (cap - used) / cap * 100
		}
	}
	return 100 - usedPercent
}

func nearCapLeftText(left float64) string {
	if left <= 0 {
		return "0%"
	}
	if left < 0.1 {
		return "under 0.1%"
	}
	return shortNumber(left) + "%"
}
