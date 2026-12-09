package board

import "github.com/avivsinai/agent-message-queue/internal/team"

// teamRecordFacts is the board's read-only projection of a published team
// record. internal/team owns its on-disk format and reads every field.
type teamRecordFacts struct {
	repo    string
	created string
	closed  bool
}

func readTeamRecords(baseRoot string) (map[string]teamRecordFacts, error) {
	records, err := team.List(baseRoot)
	if err != nil {
		return nil, err
	}
	out := make(map[string]teamRecordFacts, len(records))
	for _, record := range records {
		out[record.Session] = teamRecordFacts{
			repo:    teamRepoLabel("", record.Repo),
			created: record.CreatedUTC,
			closed:  record.State == "closed",
		}
	}
	return out, nil
}
