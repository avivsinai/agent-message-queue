package board

import "slices"

const healthProblemVisibleLimit = 5

// HealthProblem is one Health-page problem. State is the typed problem kind.
type HealthProblem struct {
	Name   string
	State  string
	Detail string
}

// buildHealthProblems keeps the existing Status problem order by severity,
// then name, kind and detail for a deterministic split. Partial sources stay
// in the Sources table; they are not problems for a lead to fix.
func buildHealthProblems(m Model) (visible, hidden []HealthProblem) {
	return healthProblemsForStatus(statusForModel(m))
}

func healthProblemsForStatus(status StatusView) (visible, hidden []HealthProblem) {
	rows := make([]HealthProblem, 0, len(status.Problems))
	for _, problem := range status.Problems {
		rows = append(rows, HealthProblem{Name: healthProblemName(problem), State: string(problem.Kind), Detail: problem.Text})
	}
	slices.SortStableFunc(rows, func(a, b HealthProblem) int {
		severityA, severityB := problemSeverity(ProblemKind(a.State)), problemSeverity(ProblemKind(b.State))
		if severityA != severityB {
			return severityA - severityB
		}
		if a.Name != b.Name {
			if a.Name < b.Name {
				return -1
			}
			return 1
		}
		if a.State != b.State {
			if a.State < b.State {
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
	if len(rows) <= healthProblemVisibleLimit {
		return rows, []HealthProblem{}
	}
	return rows[:healthProblemVisibleLimit], rows[healthProblemVisibleLimit:]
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
