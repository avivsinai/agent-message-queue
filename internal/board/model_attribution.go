package board

import (
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

// ModelAttribution is the model in force for a seat at one time. Status is
// confirmed, declared_unconfirmed, or unknown. Reason explains unknown data;
// Team and Repo remain declared facts even when the model is unknown.
type ModelAttribution struct {
	Model     string
	Status    string
	Reason    string
	Team      string
	Repo      *string `json:"-"`
	RepoLabel string
}

// ModelAt returns the declared model in the team record open at at, then asks
// the existing usage history for confirmation through an exact conversation
// binding. Missing confirmation never erases the declaration. A different
// reported model is unknown, never replaced with the declared model.
func (s Snapshot) ModelAt(seat usage.RosterKey, at time.Time) ModelAttribution {
	if at.IsZero() || s.BaseRoot == "" || seat.Handle == "" {
		return ModelAttribution{Status: ModelUnknown, Reason: "model_history_missing"}
	}
	listing, err := team.ReadAll(s.BaseRoot)
	if err != nil {
		return ModelAttribution{Status: ModelUnknown, Reason: "team_record_unavailable"}
	}
	missingHistory := false
	for _, record := range listing.Teams {
		if record.Session != seat.Session {
			continue
		}
		created, err := time.Parse(time.RFC3339, record.CreatedUTC)
		active := err == nil && !at.Before(created)
		if active && record.ClosedUTC != "" {
			closed, err := time.Parse(time.RFC3339, record.ClosedUTC)
			active = err == nil && at.Before(closed)
		}
		for _, seatRecord := range append([]team.Seat{record.Lead}, record.Coders...) {
			if seatRecord.Handle != seat.Handle {
				continue
			}
			if !active {
				missingHistory = true
				continue
			}
			declared, ok := team.ModelAt(seatRecord, at)
			if !ok {
				return ModelAttribution{Status: ModelUnknown, Reason: "model_history_missing"}
			}
			declared = NormalizeModelID(declared)
			if declared == "" {
				return ModelAttribution{Status: ModelUnknown, Reason: "declared_model_unavailable"}
			}
			repo := record.Repo
			result := ModelAttribution{
				Model: declared, Status: ModelDeclaredUnconfirmed,
				Team: record.Name, Repo: &repo, RepoLabel: modelRepoName(&repo),
			}
			if s.Usage == nil {
				return result
			}
			return s.confirmModel(result, seat, at)
		}
	}
	if missingHistory {
		return ModelAttribution{Status: ModelUnknown, Reason: "model_history_missing"}
	}
	for _, skipped := range listing.Skipped {
		if strings.EqualFold(skipped.Name, seat.Session+".json") {
			return ModelAttribution{Status: ModelUnknown, Reason: "team_record_unreadable"}
		}
	}
	return ModelAttribution{Status: ModelUnknown, Reason: "seat_not_declared"}
}

func (s Snapshot) confirmModel(result ModelAttribution, seat usage.RosterKey, at time.Time) ModelAttribution {
	mapping := UsageMapping(s.nativeConversations())
	started, conflicting := seatStartTimes(s.Input.Results)
	if conflicting[seat] {
		return result
	}
	var latest time.Time
	var model string
	for _, observation := range s.Usage.ModelObservations {
		if mapped, ok := mapping[usage.SessionRef{Harness: observation.Harness, ID: observation.ConversationID}]; !ok || mapped != seat {
			continue
		}
		if observation.At.IsZero() || observation.At.After(at) ||
			(!started[seat].IsZero() && observation.At.Before(started[seat])) {
			continue
		}
		observed := NormalizeModelID(observation.Model)
		if observation.At.Equal(latest) && observed != model {
			result.Model, result.Status, result.Reason = "", ModelUnknown, "model_mismatch"
			return result
		}
		if observation.At.After(latest) {
			latest, model = observation.At, observed
		}
	}
	if latest.IsZero() || model == "" {
		return result
	}
	if model != result.Model {
		result.Model, result.Status, result.Reason = "", ModelUnknown, "model_mismatch"
		return result
	}
	result.Status = ModelConfirmed
	return result
}

func (s Snapshot) nativeConversations() []Conversation {
	var conversations []Conversation
	for _, result := range s.Input.Results {
		if result.Result.AMQ != nil {
			conversations = append(conversations, result.Result.AMQ.Conversations...)
		}
	}
	return conversations
}

func seatStartTimes(results []NamedResult) (map[usage.RosterKey]time.Time, map[usage.RosterKey]bool) {
	started := map[usage.RosterKey]time.Time{}
	conflicting := map[usage.RosterKey]bool{}
	for _, result := range results {
		for _, entry := range result.Result.Roster {
			seat := usage.RosterKey{Session: entry.Session, Handle: entry.Handle}
			if previous, ok := started[seat]; ok && !previous.Equal(entry.StartedAt) {
				conflicting[seat] = true
			} else if !ok {
				started[seat] = entry.StartedAt
			}
		}
	}
	return started, conflicting
}
