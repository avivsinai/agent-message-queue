package board

import (
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/team"
)

// teamRecordFacts is the board's read-only projection of a published team
// record. internal/team owns its on-disk format and reads every field.
type teamRecordFacts struct {
	repo       string
	created    string
	closed     bool
	unreadable bool
}

func readTeamRecords(baseRoot string) (map[string]teamRecordFacts, error) {
	listing, err := team.ReadAll(baseRoot)
	if err != nil {
		return nil, err
	}
	out := make(map[string]teamRecordFacts, len(listing.Teams)+len(listing.Skipped))
	for _, record := range listing.Teams {
		out[record.Session] = teamRecordFacts{
			repo:    teamRepoLabel("", record.Repo),
			created: record.CreatedUTC,
			closed:  record.State == "closed",
		}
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
