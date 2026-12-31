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
// in the Sources table; they are not problems for a lead to fix. A prompt
// that only the owner can answer stands first and is never folded: the lead
// fact counts it, so the owner must see its row. The limit counts the other
// rows only.
func buildHealthProblems(status StatusView) (visible, hidden []HealthProblem) {
	var rows []HealthProblem
	for _, problem := range status.Problems {
		row := HealthProblem{Name: healthProblemName(problem), State: string(problem.Kind), Detail: problem.Text}
		if status.ownerPrompt(problem) {
			visible = append(visible, row)
		} else {
			rows = append(rows, row)
		}
	}
	slices.SortStableFunc(visible, compareHealthProblems)
	slices.SortStableFunc(rows, compareHealthProblems)
	if len(rows) <= healthProblemVisibleLimit {
		return append(visible, rows...), []HealthProblem{}
	}
	return append(visible, rows[:healthProblemVisibleLimit]...), rows[healthProblemVisibleLimit:]
}

func compareHealthProblems(a, b HealthProblem) int {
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
