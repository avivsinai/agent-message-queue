package board

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	usagefacts "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

type teamRecordFacts struct {
	name       string
	repo       string
	created    string
	closed     bool
	unreadable bool
	models     map[usagefacts.RosterKey]string
}

// readTeamRecords preserves the legacy display facts. History-aware views use
// readTeamRecordsAt so a declaration takes effect only at its stated time.
func readTeamRecords(baseRoot string) (map[string]teamRecordFacts, error) {
	return readTeamRecordsAt(baseRoot, time.Time{})
}

func readTeamRecordsAt(baseRoot string, at time.Time) (map[string]teamRecordFacts, error) {
	if baseRoot == "" {
		return nil, fmt.Errorf("unpinned team root")
	}
	_, err := os.Stat(filepath.Join(baseRoot, "extensions", "amq-team", "teams"))
	if os.IsNotExist(err) {
		return map[string]teamRecordFacts{}, nil
	}
	if err != nil {
		return nil, err
	}
	listing, err := team.ReadAll(baseRoot)
	if err != nil {
		return nil, err
	}
	out := make(map[string]teamRecordFacts, len(listing.Teams)+len(listing.Skipped))
	for _, record := range listing.Teams {
		facts := teamRecordFacts{
			name:    record.Name,
			repo:    teamRepoLabel("", record.Repo),
			created: record.CreatedUTC,
			closed:  record.State == "closed",
			models:  map[usagefacts.RosterKey]string{},
		}
		for _, seat := range append([]team.Seat{record.Lead}, record.Coders...) {
			model := seat.Model
			if !at.IsZero() {
				model, _ = team.ModelAt(seat, at)
			}
			facts.models[usagefacts.RosterKey{Session: record.Session, Handle: seat.Handle}] = model
		}
		out[record.Session] = facts
	}
	for _, skipped := range listing.Skipped {
		session := strings.TrimSuffix(skipped.Name, ".json")
		// A recordless base has no empty-named record of its own.
		if session == "" {
			continue
		}
		if _, valid := out[session]; !valid {
			out[session] = teamRecordFacts{unreadable: true}
		}
	}
	return out, nil
}
