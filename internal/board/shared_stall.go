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

type sharedStall struct {
	stations []Station
	first    time.Time
	last     time.Time
}

// groupSharedStalls replaces only the stall-family findings for a majority
// of a session's counted seats that stopped inside one short window. Every
// original reason and activity time remains in the grouped text. Dead wakes,
// dialogs and plan limits retain their separate remedies.
func groupSharedStalls(m Model, cfg Config, now time.Time, problems []Problem, diskFreeBytes *uint64) []Problem {
	problems = groupSharedModelErrors(m, problems)
	groups := map[string]*sharedStall{}
	counted := map[string]int{}
	for _, st := range m.Stations {
		if st.Counted {
			counted[st.Session]++
		}
		switch st.State {
		case StationDialog, StationModelError, StationLimit:
			continue
		}
		at := st.LastActivity
		if at.IsZero() || at.After(now) || now.Sub(at) < cfg.LivenessWindow {
			continue
		}
		// Two adjacent minute buckets cover a window that crosses a minute
		// boundary without requiring exact timestamp equality.
		for delta := time.Duration(0); delta < sharedStallWindow; delta += time.Minute {
			key := st.Session + "\x00" + at.UTC().Add(-delta).Truncate(time.Minute).Format(time.RFC3339)
			if groups[key] == nil {
				groups[key] = &sharedStall{first: at, last: at}
			}
			if at.Before(groups[key].first) {
				groups[key].first = at
			}
			if at.After(groups[key].last) {
				groups[key].last = at
			}
			groups[key].stations = append(groups[key].stations, st)
		}
	}
	var best *sharedStall
	for _, group := range groups {
		group.stations = slices.DeleteFunc(group.stations, func(st Station) bool {
			return !slices.ContainsFunc(problems, func(p Problem) bool {
				return p.Session == st.Session && p.Handle == st.Handle && slices.Contains([]ProblemKind{ProblemSeatStalled, ProblemSeatSilentOnWork, ProblemNotWorked}, p.Kind)
			})
		})
		if len(group.stations) < sharedStallMinimumSeats || len(group.stations)*2 <= counted[group.stations[0].Session] {
			continue
		}
		if best == nil || len(group.stations) > len(best.stations) || len(group.stations) == len(best.stations) && group.first.Before(best.first) {
			best = group
		}
	}
	if best == nil {
		return problems
	}
	grouped := map[string]bool{}
	for _, st := range best.stations {
		grouped[st.Session+"\x00"+st.Handle] = true
	}
	var out []Problem
	for _, p := range problems {
		if grouped[p.Session+"\x00"+p.Handle] && slices.Contains([]ProblemKind{ProblemSeatStalled, ProblemSeatSilentOnWork, ProblemNotWorked}, p.Kind) {
			continue
		}
		out = append(out, p)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%d seats stopped within two minutes (%s–%s).", len(best.stations), best.first.UTC().Format("15:04:05Z"), best.last.UTC().Format("15:04:05Z"))
	if diskFreeBytes != nil && *diskFreeBytes < diskFreeFloorBytes {
		fmt.Fprintf(&text, " Queue volume has %s free (1 GiB floor).", binaryByteSize(*diskFreeBytes))
	}
	slices.SortFunc(best.stations, func(a, b Station) int { return strings.Compare(a.Handle, b.Handle) })
	for _, st := range best.stations {
		fmt.Fprintf(&text, "\n- %s/%s: last activity %s", st.Session, st.Handle, st.LastActivity.UTC().Format(time.RFC3339))
		for _, p := range problems {
			if p.Session == st.Session && p.Handle == st.Handle && slices.Contains([]ProblemKind{ProblemSeatStalled, ProblemSeatSilentOnWork, ProblemNotWorked}, p.Kind) {
				fmt.Fprintf(&text, "; %s", p.Text)
			}
		}
	}
	return append(out, Problem{Kind: ProblemFleetStalled, Session: best.stations[0].Session, Text: text.String()})
}

// groupSharedModelErrors retains each exact model stop for the existing
// bounded retry planner. The public grouped problem never serializes it.
func groupSharedModelErrors(m Model, problems []Problem) []Problem {
	groups := map[string][]Problem{}
	counted := map[string]int{}
	for _, st := range m.Stations {
		if st.Counted {
			counted[st.Session]++
		}
	}
	for _, p := range problems {
		if p.Kind != ProblemSeatModelError || p.modelStop.Detail == "" || p.modelStop.At.IsZero() {
			continue
		}
		at := p.modelStop.At.UTC()
		for delta := time.Duration(0); delta < sharedStallWindow; delta += time.Minute {
			key := p.Session + "\x00" + normalizedModelError(p.modelStop.Detail) + "\x00" + at.Add(-delta).Truncate(time.Minute).Format(time.RFC3339)
			groups[key] = append(groups[key], p)
		}
	}
	var best []Problem
	for _, group := range groups {
		if len(group) >= sharedStallMinimumSeats && len(group)*2 > counted[group[0].Session] && len(group) > len(best) {
			best = group
		}
	}
	if best == nil {
		return problems
	}
	slices.SortFunc(best, func(a, b Problem) int { return strings.Compare(a.Handle, b.Handle) })
	grouped := map[string]bool{}
	var text strings.Builder
	fmt.Fprintf(&text, "%d seats share one model error: %s", len(best), best[0].modelStop.Detail)
	for _, p := range best {
		grouped[p.Session+"\x00"+p.Handle] = true
		individual := strings.TrimSpace(strings.ReplaceAll(p.Text, p.modelStop.Detail, "shared error above"))
		fmt.Fprintf(&text, "\n- %s/%s: model error at %s; %s", p.Session, p.Handle, p.modelStop.At.UTC().Format(time.RFC3339), individual)
	}
	var out []Problem
	for _, p := range problems {
		if p.Kind == ProblemSeatModelError && grouped[p.Session+"\x00"+p.Handle] {
			continue
		}
		out = append(out, p)
	}
	return append(out, Problem{Kind: ProblemFleetStalled, Session: best[0].Session, Text: text.String(), groupedRetryEvidence: slices.Clone(best)})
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
