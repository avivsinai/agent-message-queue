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
)

// groupSharedStalls replaces only the stall-family findings for a majority
// of a session's counted seats that stopped inside one short window. Every
// original reason and activity time remains in the grouped text. Dead wakes,
// dialogs and plan limits retain their separate remedies.
func groupSharedStalls(m Model, cfg Config, now time.Time, problems []Problem, diskFreeBytes *uint64) []Problem {
	problems = groupSharedModelErrors(m, problems)
	counted := map[string]int{}
	eligible := map[string]bool{}
	for _, p := range problems {
		if isSharedStallProblem(p) {
			eligible[p.Session+"\x00"+p.Handle] = true
		}
	}
	var candidates []Station
	for _, st := range m.Stations {
		if st.Counted {
			counted[st.Session]++
		}
		at := st.LastActivity
		if !st.Counted || !eligible[st.Session+"\x00"+st.Handle] || at.IsZero() || at.After(now) || now.Sub(at) < cfg.LivenessWindow {
			continue
		}
		candidates = append(candidates, st)
	}
	slices.SortStableFunc(candidates, func(a, b Station) int { return a.LastActivity.Compare(b.LastActivity) })
	claimed := map[string]bool{}
	for start, first := range candidates {
		if claimed[first.Session+"\x00"+first.Handle] {
			continue
		}
		var stations []Station
		for _, st := range candidates[start:] {
			if st.Session == first.Session && !claimed[st.Session+"\x00"+st.Handle] && st.LastActivity.Sub(first.LastActivity) <= sharedStallWindow {
				stations = append(stations, st)
			}
		}
		if len(stations) < sharedStallMinimumSeats || len(stations)*2 <= counted[first.Session] {
			continue
		}
		handles := map[string]bool{}
		for _, st := range stations {
			handles[st.Handle] = true
			claimed[st.Session+"\x00"+st.Handle] = true
		}
		var out []Problem
		for _, p := range problems {
			if p.Session == first.Session && handles[p.Handle] && isSharedStallProblem(p) {
				continue
			}
			out = append(out, p)
		}
		grouped := sharedStallProblem(stations, problems, diskFreeBytes)
		problems = append(out, grouped)
	}
	return problems
}

func sharedStallProblem(stations []Station, problems []Problem, diskFreeBytes *uint64) Problem {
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
	return Problem{Kind: ProblemFleetStalled, Session: stations[0].Session, CardID: "stall:" + last.UTC().Format(time.RFC3339), Text: text.String()}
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
	var candidates []Problem
	for _, p := range problems {
		if p.Kind != ProblemSeatModelError || p.modelStop.Detail == "" || p.modelStop.At.IsZero() {
			continue
		}
		countedSeat := slices.ContainsFunc(m.Stations, func(st Station) bool {
			return st.Session == p.Session && st.Handle == p.Handle && st.Counted
		})
		if countedSeat {
			candidates = append(candidates, p)
		}
	}
	slices.SortStableFunc(candidates, func(a, b Problem) int { return a.modelStop.At.Compare(b.modelStop.At) })
	claimed := map[string]bool{}
	for start, first := range candidates {
		if claimed[first.Session+"\x00"+first.Handle] {
			continue
		}
		cause := normalizedModelError(first.modelStop.Detail)
		var selected []Problem
		for _, p := range candidates[start:] {
			if p.Session == first.Session && normalizedModelError(p.modelStop.Detail) == cause && !claimed[p.Session+"\x00"+p.Handle] && p.modelStop.At.Sub(first.modelStop.At) <= sharedStallWindow {
				selected = append(selected, p)
			}
		}
		if len(selected) < sharedStallMinimumSeats || len(selected)*2 <= counted[first.Session] {
			continue
		}
		slices.SortFunc(selected, func(a, b Problem) int { return strings.Compare(a.Handle, b.Handle) })
		var text strings.Builder
		fmt.Fprintf(&text, "%d seats share one model error: %s", len(selected), selected[0].modelStop.Detail)
		for _, p := range selected {
			claimed[p.Session+"\x00"+p.Handle] = true
			individual := strings.TrimSpace(strings.ReplaceAll(p.Text, p.modelStop.Detail, "shared error above"))
			fmt.Fprintf(&text, "\n- %s/%s: model error at %s; %s", p.Session, p.Handle, p.modelStop.At.UTC().Format(time.RFC3339), individual)
		}
		var out []Problem
		for _, p := range problems {
			if p.Kind != ProblemSeatModelError || !claimed[p.Session+"\x00"+p.Handle] {
				out = append(out, p)
			}
		}
		problems = append(out, Problem{Kind: ProblemFleetStalled, Session: first.Session, CardID: "model:" + cause, Text: text.String(), groupedRetryEvidence: slices.Clone(selected)})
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
