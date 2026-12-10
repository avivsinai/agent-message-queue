package board

import (
	"encoding/json"
	"time"
)

func modelErrorNoticeClass(stop ModelStop) string {
	if stop.Class == "" {
		return "unknown"
	}
	return stop.Class
}

// The inherited detail-key entry can be moved only when the current problems
// prove it was the same single notice. A degraded or ambiguous projection
// keeps its evidence instead of manufacturing a repeat notice on upgrade.
func migrateLegacyModelErrorDeliveries(delivered map[deliveredEntry]time.Time, problems []Problem) bool {
	for _, problem := range problems {
		if problem.Kind != ProblemSeatModelError {
			continue
		}
		legacy, _ := json.Marshal([]string{string(problem.Kind), problem.Session, problem.Handle, problem.modelStop.SessionID, problem.modelStop.Detail})
		for entry, at := range delivered {
			if entry.Incident != string(legacy) {
				continue
			}
			delete(delivered, entry)
			entry.Incident = problem.Incident()
			delivered[entry] = at
			return true
		}
	}
	return false
}

// legacyModelErrorIncident recreates the notice identity used before 7bea.
func legacyModelErrorIncident(p Problem) string {
	raw, _ := json.Marshal([]string{string(p.Kind), p.Session, p.Handle, p.modelStop.SessionID, p.modelStop.Detail})
	return string(raw)
}
