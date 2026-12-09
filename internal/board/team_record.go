package board

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

const teamRecordLimit = 16 << 10

// teamRecord carries the owner-recorded open time. Unreadable and absent
// records are distinct; the path never enters the public face.
type teamRecord struct {
	Created   string
	ReadError bool
}

type teamRecordJSON struct {
	SchemaVersion int    `json:"schema_version"`
	Session       string `json:"session"`
	Created       string `json:"created"`
}

// readTeamRecord reads only a named session's record under the pinned base
// root. The unnamed base roster has no named-session record.
func readTeamRecord(baseRoot, session string) (teamRecord, error) {
	if session == "" {
		return teamRecord{}, nil
	}
	if baseRoot == "" {
		return teamRecord{ReadError: true}, errors.New("team base root not recorded")
	}
	if !fs.ValidPath(session) || session == "." || filepath.Base(session) != session {
		return teamRecord{ReadError: true}, errors.New("invalid team session")
	}
	data, exists, err := ownedfile.ReadSetting(filepath.Join(baseRoot, "extensions", "teams"), session+".json", "Team record", teamRecordLimit, 0)
	if err != nil {
		return teamRecord{ReadError: true}, errors.New("team record cannot be read")
	}
	if !exists {
		return teamRecord{}, nil
	}
	if !utf8.Valid(data) {
		return teamRecord{ReadError: true}, errors.New("invalid team record")
	}
	var record teamRecordJSON
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil || record.SchemaVersion != 1 || record.Session != session {
		return teamRecord{ReadError: true}, errors.New("invalid team record")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return teamRecord{ReadError: true}, errors.New("invalid team record")
	}
	if record.Created != "" {
		if _, err := time.Parse(time.RFC3339, record.Created); err != nil {
			return teamRecord{ReadError: true}, errors.New("invalid team record")
		}
	}
	return teamRecord{Created: record.Created}, nil
}
