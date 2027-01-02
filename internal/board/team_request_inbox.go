package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// teamRequestInbox projects the owner-action journal, not the private launch
// plan. The public request is the exact plan the owner is asked to approve;
// Payload (which can contain launch credentials) never enters an OwnerItem.
func teamRequestInbox(s Snapshot, now time.Time) (items []OwnerItem, answered []AnsweredItem, err error) {
	records, err := s.readTeamRequestRecords()
	if err != nil {
		return []OwnerItem{{
			ID: "team-requests-unavailable", Kind: "team_request",
			Title:    "Team requests unavailable",
			Summary:  "The saved team request journal could not be read.",
			NoAnswer: "Reload after the board journal is repaired. No team was created.",
			Since:    now,
		}}, nil, nil
	}
	for i := range records {
		record := records[i]
		request := record.TeamRequest
		if request == nil {
			continue
		}
		if !record.Terminal {
			item := OwnerItem{
				ID: record.ActionID, Kind: "team_request", Door: DoorOneWay,
				Title:   "Create team " + request.Request.Name,
				Summary: "Approve only this saved request. The server checks the plan again before creating anything.",
				From:    ownerFromLabel(Participant{Session: request.Requester.Session, Handle: request.Requester.Handle}),
				Since:   teamRequestCreated(record),
				Options: []OwnerOption{
					{Label: TeamRequestApprove, Effect: format.DecisionEffectAllow, Summary: "Create this exact team after a fresh server preview."},
					{Label: TeamRequestDecline, Effect: format.DecisionEffectDeny, Summary: "Decline the request. No team is created."},
				},
				teamSession:     request.Requester.Session,
				teamRequest:     &record,
				displayedDigest: request.PlanDigest,
			}
			if request.TrustRequired {
				item.Summary = teamRequestTrustLine(*request)
				item.Notes = teamRequestTrustNotes(*request)
			}
			if request.Launch != nil {
				item.Title = "Launch team " + request.Launch.Session
				item.Summary = "Approve only this exact launch. The server checks the plan again before starting seats."
				item.Body = request.Launch.Question
				item.Options = []OwnerOption{
					{Label: TeamRequestApprove, Effect: format.DecisionEffectAllow, Summary: "Start this exact team launch."},
					{Label: TeamRequestDecline, Effect: format.DecisionEffectDeny, Summary: "Decline the request. Start no seats and save no trust."},
				}
			}
			if teamRequestPending(record) {
				item.ReplyBy = &request.ExpiresAt
				item.teamRequestPrevious = priorTeamRequestDenial(records, record)
			} else if request.Launch != nil {
				item.Title = "Team launch " + request.Launch.Session + " — start outcome not confirmed"
				item.Summary = "The launch may already have run. Do not approve or start it again from this card."
				item.NoAnswer = "Inspect the session in the owner terminal. This card never executes a second launch."
				item.Options = nil
			} else if record.State == TeamRequestLaunchPrepared || record.State == TeamRequestStarting {
				item.Title = "Team request " + request.Request.Name + " — Approved, start not confirmed"
				if record.State == TeamRequestStarting {
					item.Title = "Team request " + request.Request.Name + " — starting"
				}
				if record.Result.Reason != "" {
					item.Summary = record.Result.Reason
				} else if !request.TrustRequired {
					item.Summary = "The approval was saved. The start outcome is not confirmed."
				}
				item.Options = []OwnerOption{{Label: TeamRequestCheckAgain, Effect: format.DecisionEffectAllow, Summary: "Check the seats again. Launch nothing."}}
			} else {
				item.Title = "Team request " + request.Request.Name + " needs recovery"
				item.Summary = "The approved request reached " + record.State + ". No additional launch choice is available on this card."
				item.NoAnswer = "Resume with amq team new --action-id " + record.ActionID + " in the owner terminal. No further board approval is available."
				item.Options = nil
			}
			items = append(items, item)
			continue
		}
		if record.Terminal {
			title := "Team request: " + request.Request.Name
			if request.Launch != nil {
				title = "Team launch: " + request.Launch.Session
			}
			answered = append(answered, AnsweredItem{
				ID:     "team-request/" + record.ActionID,
				Title:  title,
				From:   ownerFromLabel(Participant{Session: request.Requester.Session, Handle: request.Requester.Handle}),
				Answer: teamRequestOutcomeWords(record), AnsweredAt: teamRequestCreated(record), journalOnly: true,
			})
		}
	}
	return items, answered, nil
}

func teamRequestPending(record OwnerActionRecord) bool {
	return !record.Terminal && record.State == OwnerActionPending
}

func teamRequestAnswerable(record OwnerActionRecord) bool {
	return !record.Terminal && (record.State == OwnerActionPending || record.State == TeamRequestLaunchPrepared || record.State == TeamRequestStarting)
}

func teamRequestTrustLine(request TeamRequest) string {
	return fmt.Sprintf("This also trusts exactly this launch: %s, %d seats", clean(request.TrustProjectRoot), len(request.TrustSeats))
}

func teamRequestTrustNotes(request TeamRequest) []Action {
	notes := make([]Action, 0, len(request.TrustSeats))
	for _, seat := range request.TrustSeats {
		line := seat.Handle + ": " + Quote(seat.Argv)
		if len(seat.BypassArgs) > 0 {
			line += " (bypass arguments: " + Quote(seat.BypassArgs) + ")"
		}
		notes = append(notes, Action{Command: clean(line)})
	}
	return notes
}

func teamRequestCreated(record OwnerActionRecord) time.Time {
	created, _ := ownerActionTime(record.ActionID)
	return created
}

func priorTeamRequestDenial(records []OwnerActionRecord, current OwnerActionRecord) string {
	if current.TeamRequest == nil {
		return ""
	}
	var latest *OwnerActionRecord
	for i := range records {
		candidate := &records[i]
		if candidate.ActionID == current.ActionID || !candidate.Terminal || candidate.Result.Outcome != "declined" ||
			candidate.Fingerprint != current.Fingerprint || candidate.TeamRequest == nil ||
			candidate.TeamRequest.Requester != current.TeamRequest.Requester {
			continue
		}
		if latest == nil || teamRequestCreated(*candidate).After(teamRequestCreated(*latest)) {
			latest = candidate
		}
	}
	if latest == nil {
		return ""
	}
	return fmt.Sprintf("Previous request %s was declined: %s", latest.ActionID, latest.Result.Reason)
}

func teamRequestOutcomeWords(record OwnerActionRecord) string {
	if record.TeamRequest == nil {
		return "Team request completed."
	}
	if record.TeamRequest.Launch != nil {
		return teamLaunchOutcomeWords(record)
	}
	outcome := record.Result.Outcome
	if (outcome == "" || outcome == "done") && record.State == "complete" {
		outcome = "created"
	}
	switch outcome {
	case "created":
		message := "Created team " + record.TeamRequest.Request.Name + "."
		if record.TeamRequest.NoticeID == "" {
			return message + " Requester notification is not confirmed."
		}
		return message + " The requester was notified."
	case "start_failed":
		message := "Startup failed for team " + record.TeamRequest.Request.Name + "."
		if record.Result.Reason != "" {
			message += " " + record.Result.Reason
		}
		if record.TeamRequest.NoticeID == "" {
			return message + " Requester notification is not confirmed."
		}
		return message + " The requester was notified."
	case "declined":
		return "Declined. No team was created. " + record.Result.Reason
	case "expired":
		return "Expired before approval. No team was created."
	case "changed":
		return "The plan changed during the fresh server preview. No team was created."
	case TeamRequestWithdrawn:
		return "Withdrawn by the requester. No team was created."
	default:
		return "Team request completed. No new team action is available."
	}
}

// readTeamRequestRecords reads the bounded owner-action journal directly.
// Published snapshots deliberately do not contain this private journal.
func (s Snapshot) readTeamRequestRecords() (records []OwnerActionRecord, retErr error) {
	if s.BaseRoot == "" {
		return nil, nil
	}
	store := Store{BaseRoot: s.BaseRoot, Dir: filepath.Join(s.BaseRoot, "extensions", "board"), labelKey: s.labelKey}
	dir := filepath.Join(store.Dir, "owner-actions")
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("team request journal is unavailable")
	}
	handle, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := handle.Close(); closeErr != nil && retErr == nil {
			records, retErr = nil, errors.New("close team request journal")
		}
	}()
	for {
		entries, readErr := handle.ReadDir(128)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		for _, entry := range entries {
			id, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || !validOwnerActionID(id) || entry.IsDir() {
				continue
			}
			record, found, err := store.readOwnerAction(id)
			if err != nil || !found {
				return nil, errors.New("team request record is unreadable")
			}
			if record.TeamRequest == nil {
				continue
			}
			if len(records) >= maxModelChangeRecords {
				return nil, errors.New("too many team requests to inspect safely")
			}
			if record.ActionID != id || teamRequestCreated(record).IsZero() || record.TeamRequest.ExpiresAt.IsZero() {
				return nil, errors.New("invalid team request record")
			}
			records = append(records, record)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	sort.Slice(records, func(i, j int) bool { return records[i].ActionID < records[j].ActionID })
	return records, nil
}

// Keep the public request encoding checked at the projection boundary. This
// also prevents an invalid raw value from becoming a misleading exact-plan
// details block if the journal was written by an older development build.
func teamLaunchOutcomeWords(record OwnerActionRecord) string {
	session := record.TeamRequest.Launch.Session
	switch record.Result.Outcome {
	case "Started":
		message := "Started team " + session + "."
		if record.TeamRequest.NoticeID == "" && record.TeamRequest.Requester.Handle != "user" {
			return message + " Requester notification is not confirmed."
		}
		return message + " The requester was notified."
	case "declined":
		return "Declined. No seats started and no launch trust was saved."
	case "expired":
		return "Expired before approval. No seats started."
	case "changed":
		return "The launch plan changed. No seats started."
	case "refused":
		return "Launch refused. No successful start was confirmed. " + record.Result.Reason
	case "indeterminate":
		return "The launch outcome is not confirmed. Do not start it again automatically. " + record.Result.Reason
	default:
		return "Team launch completed. No new launch action is available."
	}
}

func teamLaunchPublicJSON(request TeamLaunchRequest) string {
	raw, err := json.Marshal(request)
	if err != nil {
		return ""
	}
	return string(raw)
}

func teamRequestPublicJSON(request TeamCreateRequest) string {
	raw, err := json.Marshal(request)
	if err != nil {
		return ""
	}
	return string(raw)
}
