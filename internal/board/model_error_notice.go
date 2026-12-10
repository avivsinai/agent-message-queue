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
func migrateLegacyModelErrorDeliveries(delivered map[deliveredEntry]time.Time, problems []Problem) (changed bool) {
	for _, problem := range problems {
		if problem.Kind != ProblemSeatModelError {
			continue
		}
		legacy, _ := json.Marshal([]string{string(problem.Kind), problem.Session, problem.Handle, problem.modelStop.SessionID, problem.modelStop.Detail})
		for entry, at := range delivered {
			if entry.Incident != string(legacy) || problem.Session != "" && entry.Session != problem.Session {
				continue
			}
			delete(delivered, entry)
			entry.Incident = problem.Incident()
			delivered[entry] = at
		}
	}
	return changed
}

// Incomplete model-stop evidence is not a successful turn. Preserve the
// outage's notice reservation through in-flight and higher-priority dialog
// states so its eventual retry error does not repeat the lead alert.
func modelErrorNoticeRetained(incident string, model Model) bool {
	var key []string
	if json.Unmarshal([]byte(incident), &key) != nil || len(key) != 5 || key[0] != string(ProblemSeatModelError) {
		return false
	}
	for _, st := range model.Stations {
		if st.Session != key[1] || st.Handle != key[2] {
			continue
		}
		stop := st.ModelStop
		if stop.Completed || st.State == StationWorking || st.State == StationQuiet {
			return false
		}
		if stop.Detail != "" && (!stop.Retry || stop.Model != key[3] || modelErrorNoticeClass(stop) != key[4]) {
			return false
		}
		// Empty/intermediate and prompt-precedence evidence is unresolved.
		// The next genuine error with this identity keeps the reservation.
		return true
	}
	return false
}
