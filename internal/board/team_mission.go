package board

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

const teamMissionRecordLimit = 16 << 10
const teamRepoKeyLimit = 200

// TeamMission is an optional owner-authored record. An unreadable record is
// distinct from an absent one; neither causes a mission to be inferred from
// agent messages. The public face never includes the record path.
type TeamMission struct {
	Text      string `json:"mission"`
	UpdatedAt string `json:"updated_at,omitempty"`
	RepoKey   string `json:"repo_key,omitempty"`
	Created   string `json:"created,omitempty"`
	ReadError bool   `json:"read_error,omitempty"`
}

type teamMissionRecord struct {
	SchemaVersion int    `json:"schema_version"`
	Session       string `json:"session"`
	Mission       string `json:"mission"`
	UpdatedAt     string `json:"updated_at"`
	RepoKey       string `json:"repo_key"`
	Created       string `json:"created"`
}

// readTeamMission reads only a named session's record under the pinned base
// root. The unnamed base roster has no named-session mission record.
func readTeamMission(baseRoot, session string) (TeamMission, error) {
	if session == "" {
		return TeamMission{}, nil
	}
	if baseRoot == "" {
		return TeamMission{ReadError: true}, errors.New("team base root not recorded")
	}
	if !fs.ValidPath(session) || session == "." || filepath.Base(session) != session {
		return TeamMission{ReadError: true}, errors.New("invalid team session")
	}
	data, exists, err := ownedfile.ReadSetting(filepath.Join(baseRoot, "extensions", "teams"), session+".json", "Team Mission", teamMissionRecordLimit, 0)
	if err != nil {
		return TeamMission{ReadError: true}, errors.New("team mission cannot be read")
	}
	if !exists {
		return TeamMission{}, nil
	}
	if !utf8.Valid(data) {
		return TeamMission{ReadError: true}, errors.New("invalid team mission record")
	}
	var record teamMissionRecord
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil || record.SchemaVersion != 1 || record.Session != session {
		return TeamMission{ReadError: true}, errors.New("invalid team mission record")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return TeamMission{ReadError: true}, errors.New("invalid team mission record")
	}
	if _, err := time.Parse(time.RFC3339, record.UpdatedAt); err != nil {
		return TeamMission{ReadError: true}, errors.New("invalid team mission record")
	}
	if record.Created != "" {
		if _, err := time.Parse(time.RFC3339, record.Created); err != nil {
			return TeamMission{ReadError: true}, errors.New("invalid team mission record")
		}
	}
	if !teamRepoKeyValid(record.RepoKey) {
		return TeamMission{ReadError: true}, errors.New("invalid team mission record")
	}
	out := TeamMission{RepoKey: record.RepoKey, Created: record.Created}
	if strings.TrimSpace(record.Mission) != "" {
		out.Text, out.UpdatedAt = record.Mission, record.UpdatedAt
	}
	return out, nil
}

func teamRepoKeyValid(value string) bool {
	if value == "" {
		return true
	}
	if utf8.RuneCountInString(value) > teamRepoKeyLimit || value != strings.TrimSpace(value) || strings.ContainsAny(value, `/\\`) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
