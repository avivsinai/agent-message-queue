package board

import "slices"

const healthProblemVisibleLimit = 5

// HealthProblem is one Health-page problem. State is the typed problem kind,
// or "partial" for an enabled source whose read was incomplete.
type HealthProblem struct {
	Name   string
	State  string
	Detail string
}

// BuildHealthProblems keeps the existing Status problem order by severity,
// then names tied rows for a deterministic split. Partial sources follow the
// problems in source-name order. needsLook is the existing Health dot as 0/1.
func BuildHealthProblems(m Model) (visible, hidden []HealthProblem, needsLook int) {
	status := statusForModel(m)
	rows := make([]HealthProblem, 0, len(status.Problems)+len(m.Sources))
	for _, problem := range status.Problems {
		rows = append(rows, HealthProblem{Name: healthProblemName(problem), State: string(problem.Kind), Detail: problem.Text})
	}
	slices.SortStableFunc(rows, func(a, b HealthProblem) int {
		if a.State != b.State {
			return problemSeverity(ProblemKind(a.State)) - problemSeverity(ProblemKind(b.State))
		}
		if a.Name != b.Name {
			if a.Name < b.Name {
				return -1
			}
			return 1
		}
		if a.Detail < b.Detail {
			return -1
		}
		if a.Detail > b.Detail {
			return 1
		}
		return 0
	})
	partial := make([]HealthProblem, 0)
	for _, source := range m.Sources {
		if !source.Partial || source.Status == StatusDisabled {
			continue
		}
		detail := source.Coverage.Detail
		if detail == "" {
			detail = source.Detail
		}
		partial = append(partial, HealthProblem{Name: source.Name, State: "partial", Detail: detail})
	}
	slices.SortStableFunc(partial, func(a, b HealthProblem) int {
		if a.Name != b.Name {
			if a.Name < b.Name {
				return -1
			}
			return 1
		}
		if a.Detail < b.Detail {
			return -1
		}
		if a.Detail > b.Detail {
			return 1
		}
		return 0
	})
	rows = append(rows, partial...)
	if healthNeedsLook(m) {
		needsLook = 1
	}
	if len(rows) <= healthProblemVisibleLimit {
		return rows, []HealthProblem{}, needsLook
	}
	return rows[:healthProblemVisibleLimit], rows[healthProblemVisibleLimit:], needsLook
}

func healthProblemName(problem Problem) string {
	if problem.Source != "" {
		return problem.Source
	}
	if problem.Handle != "" {
		if problem.Session != "" {
			return problem.Session + "/" + problem.Handle
		}
		return problem.Handle
	}
	if problem.Account != "" {
		return problem.Account
	}
	if problem.CardID != "" {
		return problem.CardID
	}
	if problem.Request != "" {
		return problem.Request
	}
	return "board"
}
