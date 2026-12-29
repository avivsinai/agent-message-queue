package board

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	sharedStallWindow       = 2 * time.Minute
	sharedStallMinimumSeats = 3
	diskFreeFloorBytes      = uint64(1 << 30)
	// sharedStallCause is the incident cause of quiet seats that stopped together.
	sharedStallCause = "stall"
)

type sharedStallCandidate struct {
	session string
	cause   string
	handle  string
	at      time.Time
	station Station
	problem Problem
}

type sharedStallGroup struct {
	session string
	cause   string
	seats   []sharedStallCandidate
}

// selectSharedStallWindows applies the common counted-seat, majority, rolling
// window and claiming rules. Cause keeps model-error text and other families
// separate. The identity stays stable when another seat joins the outage.
func selectSharedStallWindows(candidates []sharedStallCandidate, counted map[string]int) []sharedStallGroup {
	slices.SortStableFunc(candidates, func(a, b sharedStallCandidate) int { return a.at.Compare(b.at) })
	claimed := map[string]bool{}
	var groups []sharedStallGroup
	for start, first := range candidates {
		if claimed[first.session+"\x00"+first.handle] {
			continue
		}
		var group sharedStallGroup
		group.session, group.cause = first.session, first.cause
		for _, candidate := range candidates[start:] {
			if candidate.session == first.session && candidate.cause == first.cause && !claimed[candidate.session+"\x00"+candidate.handle] && candidate.at.Sub(first.at) <= sharedStallWindow {
				group.seats = append(group.seats, candidate)
			}
		}
		if len(group.seats) < sharedStallMinimumSeats || len(group.seats)*2 <= counted[first.session] {
			continue
		}
		for _, candidate := range group.seats {
			claimed[candidate.session+"\x00"+candidate.handle] = true
		}
		groups = append(groups, group)
	}
	return groups
}

// groupSharedStalls replaces only the stall-family findings for a majority
// of a session's counted seats that stopped inside one short window. Every
// original reason and activity time remains in the grouped text. Dead wakes,
// dialogs and plan limits retain their separate remedies.
func groupSharedStalls(m Model, cfg Config, now time.Time, problems []Problem, diskFreeBytes *uint64) []Problem {
	problems = groupSharedModelErrors(m, groupModelOutages(m, now, problems))
	counted := map[string]int{}
	eligible := map[string]bool{}
	for _, p := range problems {
		if isSharedStallProblem(p) {
			eligible[p.Session+"\x00"+p.Handle] = true
		}
	}
	var candidates []sharedStallCandidate
	for _, st := range m.Stations {
		if st.Counted {
			counted[st.Session]++
		}
		at := st.LastActivity
		if !st.Counted || !eligible[st.Session+"\x00"+st.Handle] || at.IsZero() || at.After(now) || now.Sub(at) < cfg.LivenessWindow {
			continue
		}
		candidates = append(candidates, sharedStallCandidate{session: st.Session, cause: sharedStallCause, handle: st.Handle, at: at, station: st})
	}
	for _, group := range selectSharedStallWindows(candidates, counted) {
		handles := map[string]bool{}
		var stations []Station
		for _, candidate := range group.seats {
			handles[candidate.handle] = true
			stations = append(stations, candidate.station)
		}
		var out []Problem
		for _, p := range problems {
			if p.Session == group.session && handles[p.Handle] && isSharedStallProblem(p) {
				continue
			}
			out = append(out, p)
		}
		problems = append(out, sharedStallProblem(group.session, group.cause, stations, problems, diskFreeBytes))
	}
	return problems
}

func sharedStallProblem(session, cause string, stations []Station, problems []Problem, diskFreeBytes *uint64) Problem {
	first, last := stations[0].LastActivity, stations[0].LastActivity
	var text strings.Builder
	for _, st := range stations[1:] {
		if st.LastActivity.Before(first) {
			first = st.LastActivity
		}
		if st.LastActivity.After(last) {
			last = st.LastActivity
		}
	}
	fmt.Fprintf(&text, "%d seats stopped within two minutes (%s–%s).", len(stations), first.UTC().Format("15:04:05Z"), last.UTC().Format("15:04:05Z"))
	if diskFreeBytes != nil && *diskFreeBytes < diskFreeFloorBytes {
		fmt.Fprintf(&text, " Queue volume has %s free (1 GiB floor).", binaryByteSize(*diskFreeBytes))
	}
	slices.SortFunc(stations, func(a, b Station) int { return strings.Compare(a.Handle, b.Handle) })
	for _, st := range stations {
		fmt.Fprintf(&text, "\n- %s/%s: last activity %s", st.Session, st.Handle, st.LastActivity.UTC().Format(time.RFC3339))
		for _, p := range problems {
			if p.Session == st.Session && p.Handle == st.Handle && isSharedStallProblem(p) {
				fmt.Fprintf(&text, "; %s", p.Text)
			}
		}
	}
	return Problem{Kind: ProblemFleetStalled, Session: session, CardID: cause, Text: text.String()}
}

func isSharedStallProblem(p Problem) bool {
	return slices.Contains([]ProblemKind{ProblemSeatStalled, ProblemSeatSilentOnWork, ProblemNotWorked}, p.Kind)
}

// groupSharedModelErrors retains each exact model stop for the existing
// bounded retry planner. The public grouped problem never serializes it.
func groupSharedModelErrors(m Model, problems []Problem) []Problem {
	counted := map[string]int{}
	for _, st := range m.Stations {
		if st.Counted {
			counted[st.Session]++
		}
	}
	var candidates []sharedStallCandidate
	for _, p := range problems {
		if p.Kind != ProblemSeatModelError || p.modelStop.Detail == "" || p.modelStop.At.IsZero() {
			continue
		}
		countedSeat := slices.ContainsFunc(m.Stations, func(st Station) bool {
			return st.Session == p.Session && st.Handle == p.Handle && st.Counted
		})
		if countedSeat {
			candidates = append(candidates, sharedStallCandidate{session: p.Session, cause: "model:" + normalizedModelError(p.modelStop.Detail), handle: p.Handle, at: p.modelStop.At, problem: p})
		}
	}
	for _, group := range selectSharedStallWindows(candidates, counted) {
		var selected []Problem
		for _, candidate := range group.seats {
			selected = append(selected, candidate.problem)
		}
		slices.SortFunc(selected, func(a, b Problem) int { return strings.Compare(a.Handle, b.Handle) })
		var text strings.Builder
		fmt.Fprintf(&text, "%d seats share one model error: %s", len(selected), selected[0].modelStop.Detail)
		for _, p := range selected {
			individual := strings.TrimSpace(strings.ReplaceAll(p.Text, p.modelStop.Detail, "shared error above"))
			fmt.Fprintf(&text, "\n- %s/%s: model error at %s; %s", p.Session, p.Handle, p.modelStop.At.UTC().Format(time.RFC3339), individual)
		}
		var out []Problem
		for _, p := range problems {
			if p.Kind != ProblemSeatModelError || p.Session != group.session || !slices.ContainsFunc(selected, func(selected Problem) bool { return selected.Handle == p.Handle }) {
				out = append(out, p)
			}
		}
		problems = append(out, Problem{Kind: ProblemFleetStalled, Session: group.session, CardID: group.cause, Text: text.String(), groupedRetryEvidence: slices.Clone(selected)})
	}
	return problems
}

func normalizedModelError(detail string) string {
	return strings.ToLower(strings.Join(strings.Fields(detail), " "))
}

func modelRetryEvidence(problems []Problem) []Problem {
	out := slices.Clone(problems)
	for _, p := range problems {
		out = append(out, p.groupedRetryEvidence...)
	}
	return out
}

func binaryByteSize(n uint64) string {
	if n >= 1<<30 && n%(1<<30) == 0 {
		return fmt.Sprintf("%d GiB", n/(1<<30))
	}
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", n/(1<<20))
	}
	if n >= 1<<10 && n%(1<<10) == 0 {
		return fmt.Sprintf("%d KiB", n/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
