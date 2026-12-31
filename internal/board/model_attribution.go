package board

import (
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

// ModelAttribution is the model in force for a seat at one time. ModelAt uses
// confirmed, declared_unconfirmed, or unknown; the reports also use observed
// for native evidence that no declaration confirms. Reason explains unknown
// data, Models lists the models of a mixed one, and Helpers the models that
// the seat's subagents used; Team and Repo remain declared facts even when
// the model is unknown.
type ModelAttribution struct {
	Model     string
	Status    string
	Reason    string
	Models    []string
	Helpers   []string
	Team      string
	Repo      *string `json:"-"`
	RepoLabel string
}

// usableModel returns the model that may enter rates, or "" when it is unknown.
func (a ModelAttribution) usableModel() string {
	if !ModelAttributionUsable(a.Model, a.Status) {
		return ""
	}
	return a.Model
}

type modelAttributionContext struct {
	listing     team.ListResult
	readErr     error
	mapping     map[usage.SessionRef]usage.RosterKey
	started     map[usage.RosterKey]time.Time
	conflicting map[usage.RosterKey]bool
	useMapping  map[usage.SessionRef]usage.RosterKey
}

func (s Snapshot) publishedAttribution() modelAttributionContext {
	started, conflicting := seatStartTimes(s.Input.Results)
	conversations := s.nativeConversations()
	return modelAttributionContext{
		mapping: UsageMapping(conversations), useMapping: ModelUseMapping(conversations),
		started: started, conflicting: conflicting,
	}
}

func (s Snapshot) newModelAttributionContext() modelAttributionContext {
	ctx := s.publishedAttribution()
	if s.BaseRoot != "" {
		ctx.listing, ctx.readErr = team.ReadAll(s.BaseRoot)
	}
	return ctx
}

func modelSeatDeclarationAt(listing team.ListResult, seat usage.RosterKey, at time.Time) (team.Record, team.Seat, bool, bool) {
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
			return record, seatRecord, true, missingHistory
		}
	}
	return team.Record{}, team.Seat{}, false, missingHistory
}

// ModelAt returns the declared model in the team record open at at, then asks
// the existing usage history for confirmation through an exact conversation
// binding. Missing confirmation never erases the declaration. A different
// reported model is unknown, never replaced with the declared model.
func (s Snapshot) ModelAt(seat usage.RosterKey, at time.Time) ModelAttribution {
	if at.IsZero() || s.BaseRoot == "" || seat.Handle == "" {
		return ModelAttribution{Status: ModelUnknown, Reason: "model_history_missing"}
	}
	return s.modelAtWithContext(s.newModelAttributionContext(), seat, at)
}

func (s Snapshot) modelAtWithContext(ctx modelAttributionContext, seat usage.RosterKey, at time.Time) ModelAttribution {
	result, since := s.declaredModelAt(ctx, seat, at)
	if result.Status != ModelDeclaredUnconfirmed || s.Usage == nil {
		return result
	}
	return s.confirmModel(ctx, result, seat, at, since)
}

// declaredModelAt returns the declaration in force at at, never confirmed,
// and since when it holds; else unknown and why no declaration covers at.
func (s Snapshot) declaredModelAt(ctx modelAttributionContext, seat usage.RosterKey, at time.Time) (ModelAttribution, time.Time) {
	unknown := func(reason string) (ModelAttribution, time.Time) {
		return ModelAttribution{Status: ModelUnknown, Reason: reason}, time.Time{}
	}
	if at.IsZero() || s.BaseRoot == "" || seat.Handle == "" {
		return unknown("model_history_missing")
	}
	if ctx.readErr != nil {
		return unknown("team_record_unavailable")
	}
	record, seatRecord, found, missingHistory := modelSeatDeclarationAt(ctx.listing, seat, at)
	if found {
		repo := record.Repo
		result := ModelAttribution{
			Status: ModelUnknown, Team: record.Name, Repo: &repo, RepoLabel: modelRepoName(&repo),
		}
		declared, ok := team.ModelAt(seatRecord, at)
		if !ok {
			result.Reason = "model_history_missing"
			return result, time.Time{}
		}
		declared = NormalizeModelID(declared)
		if declared == "" {
			result.Reason = "declared_model_unavailable"
			return result, time.Time{}
		}
		result.Model, result.Status = declared, ModelDeclaredUnconfirmed
		return result, modelDeclarationSince(seatRecord, at, declared)
	}
	if missingHistory {
		return unknown("model_history_missing")
	}
	for _, skipped := range ctx.listing.Skipped {
		if strings.EqualFold(skipped.Name, seat.Session+".json") {
			return unknown("team_record_unreadable")
		}
	}
	if declared, since, ok := s.managedLaunchDeclarationWithStarts(seat, at, ctx.started, ctx.conflicting); ok {
		return ModelAttribution{Model: declared, Status: ModelDeclaredUnconfirmed}, since
	}
	return unknown("seat_not_declared")
}

func (s Snapshot) confirmModel(ctx modelAttributionContext, result ModelAttribution, seat usage.RosterKey, at, declaredSince time.Time) ModelAttribution {
	if ctx.conflicting[seat] {
		return result
	}
	earliest := declaredSince
	if earliest.Before(ctx.started[seat]) {
		earliest = ctx.started[seat]
	}
	var latest time.Time
	var model string
	conflictingTime := false
	for _, observation := range s.ModelObservations {
		if mapped, ok := ctx.mapping[usage.SessionRef{Harness: observation.Harness, ID: observation.ConversationID}]; !ok || mapped != seat {
			continue
		}
		if observation.At.IsZero() || observation.At.After(at) || observation.At.Before(earliest) {
			continue
		}
		observed := NormalizeModelID(observation.Model)
		if observation.At.Equal(latest) && observed != model {
			conflictingTime = true
			continue
		}
		if observation.At.After(latest) {
			latest, model = observation.At, observed
			conflictingTime = false
		}
	}
	if conflictingTime {
		result.Model, result.Status, result.Reason = "", ModelUnknown, "model_conflict"
		return result
	}
	if latest.IsZero() || model == "" {
		return result
	}
	if !SameModel(result.Model, model) {
		result.Model, result.Status, result.Reason = "", ModelUnknown, "model_mismatch"
		return result
	}
	// A short declaration gains precision from its matching full native ID.
	result.Model = model
	result.Status = ModelConfirmed
	return result
}

// modelDeclarationSince uses team.ModelAt's selected declaration and returns
// its activation bound. ModelAt remains the owner of validity and selection.
func modelDeclarationSince(seat team.Seat, at time.Time, declared string) time.Time {
	var since time.Time
	for _, entry := range seat.Models {
		if NormalizeModelID(entry.Model) != declared {
			continue
		}
		atEntry, err := time.Parse(time.RFC3339, entry.Since)
		if err == nil && !at.Before(atEntry) && since.Before(atEntry) {
			since = atEntry
		}
	}
	return since.UTC()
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
			previous, ok := started[seat]
			if entry.LaunchIdentityConflict || ok && !previous.Equal(entry.StartedAt) {
				conflicting[seat] = true
			} else if !ok {
				started[seat] = entry.StartedAt
			}
		}
	}
	return started, conflicting
}

// managedLaunchDeclarationWithStarts reads the explicit model published by a
// managed launch. StartedAt is that launch incarnation's activation bound;
// roster values are never copied into earlier history.
func (s Snapshot) managedLaunchDeclarationWithStarts(seat usage.RosterKey, at time.Time, started map[usage.RosterKey]time.Time, conflicting map[usage.RosterKey]bool) (string, time.Time, bool) {
	if conflicting[seat] {
		return "", time.Time{}, false
	}
	since := started[seat]
	if since.IsZero() || at.Before(since) {
		return "", time.Time{}, false
	}
	declared := ""
	for _, result := range s.Input.Results {
		for _, entry := range result.Result.Roster {
			if entry.Session != seat.Session || entry.Handle != seat.Handle || !entry.StartedAt.Equal(since) {
				continue
			}
			model := NormalizeModelID(entry.Model)
			if model == "" || declared != "" && model != declared {
				return "", time.Time{}, false
			}
			declared = model
		}
	}
	return declared, since, declared != ""
}
