package board

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	ActionTeamCreate          = "team.create"
	teamCreateSchemaVersion   = 1
	teamCreatePayloadMaxBytes = 16 << 10
)

var teamCreateNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,38}[a-z0-9])?$`)

// TeamCreateCoder names a configured model alias, not a provider argument.
type TeamCreateCoder struct {
	Model string `json:"model"`
}

// TeamCreateRequest is the immutable owner request. Once an action is
// reserved, later edits to any field are a conflict rather than another team.
type TeamCreateRequest struct {
	SchemaVersion int               `json:"schema_version"`
	Name          string            `json:"name"`
	Repository    string            `json:"repository"`
	Mission       string            `json:"mission"`
	Coders        []TeamCreateCoder `json:"coders"`
}

// TeamCreateChoice is a real launch decision, never a generic confirmation.
type TeamCreateChoice struct {
	ActionID         string   `json:"action_id"`
	Kind             string   `json:"kind"`
	ReasonCode       string   `json:"reason_code"`
	AllowedDecisions []string `json:"allowed_decisions"`
}

// DecodeTeamCreatePayload decodes the versioned JSON string in the generic
// answer envelope. It rejects duplicate keys, unknown keys, non-canonical
// field types, empty instructions, and coders outside the configured bounds.
func DecodeTeamCreatePayload(payload string) (TeamCreateRequest, error) {
	return decodeTeamCreatePayload(payload, false)
}

func decodeTeamCreatePayload(payload string, allowEmptyMission bool) (TeamCreateRequest, error) {
	var request TeamCreateRequest
	if !utf8.ValidString(payload) || len(payload) > teamCreatePayloadMaxBytes {
		return request, errors.New("invalid team request size or encoding")
	}
	fields, err := teamCreateObject(payload)
	if err != nil {
		return request, err
	}
	for name := range fields {
		switch name {
		case "schema_version", "name", "repository", "mission", "coders":
		default:
			return request, errors.New("invalid team request field")
		}
	}
	if raw, ok := fields["schema_version"]; !ok || json.Unmarshal(raw, &request.SchemaVersion) != nil || request.SchemaVersion != teamCreateSchemaVersion {
		return TeamCreateRequest{}, errors.New("unsupported team request schema")
	}
	for name, destination := range map[string]*string{"name": &request.Name, "repository": &request.Repository, "mission": &request.Mission} {
		raw, ok := fields[name]
		if !ok || json.Unmarshal(raw, destination) != nil {
			return TeamCreateRequest{}, errors.New("invalid team request text")
		}
	}
	rawCoders, present := fields["coders"]
	if !present || bytes.Equal(bytes.TrimSpace(rawCoders), []byte("null")) {
		return TeamCreateRequest{}, errors.New("team request coders must be a list")
	}
	var coders []json.RawMessage
	if err := json.Unmarshal(rawCoders, &coders); err != nil || len(coders) > newTeamMaxCoders {
		return TeamCreateRequest{}, errors.New("invalid team coder list")
	}
	request.Coders = make([]TeamCreateCoder, 0, len(coders))
	for _, raw := range coders {
		coderFields, err := teamCreateObject(string(raw))
		if err != nil {
			return TeamCreateRequest{}, err
		}
		if len(coderFields) != 1 {
			return TeamCreateRequest{}, errors.New("invalid team coder fields")
		}
		var coder TeamCreateCoder
		if rawModel, ok := coderFields["model"]; !ok || json.Unmarshal(rawModel, &coder.Model) != nil {
			return TeamCreateRequest{}, errors.New("invalid team coder model")
		}
		request.Coders = append(request.Coders, coder)
	}
	if !teamCreateNamePattern.MatchString(request.Name) || request.Name == "collab" || fsq.BaseOwnsDirName(request.Name) || len(request.Name) > newTeamNameMaxBytes ||
		!newTeamAliasPattern.MatchString(request.Repository) || strings.TrimSpace(request.Repository) != request.Repository {
		return TeamCreateRequest{}, errors.New("invalid team name or repository")
	}
	if len(request.Name) > newTeamNameMaxBytes || utf8.RuneCountInString(request.Mission) > newTeamMissionCharacters ||
		!utf8.ValidString(request.Mission) || !allowEmptyMission && strings.TrimSpace(request.Mission) == "" || strings.ContainsRune(request.Mission, '\x00') {
		return TeamCreateRequest{}, errors.New("invalid team instructions")
	}
	for _, coder := range request.Coders {
		if !newTeamAliasPattern.MatchString(coder.Model) {
			return TeamCreateRequest{}, errors.New("invalid team model alias")
		}
	}
	return request, nil
}

func teamCreateObject(raw string) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("team request must be a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, errors.New("invalid team request key")
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil, errors.New("invalid team request key")
		}
		if _, exists := fields[key]; exists {
			return nil, errors.New("duplicate team request field")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, errors.New("invalid team request value")
		}
		fields[key] = value
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, errors.New("invalid team request object")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("trailing team request data")
	}
	return fields, nil
}

// isTeamCreateProgress recognizes the durable plan shape without rebuilding
// the request fingerprint: saved plans deliberately omit the owner's Mission.
// Other action journals must not enter the coder-removal decoder, while an
// invalid removal reservation still fails closed. Keep this decoder compatible
// with every retained team-create request schema.
func isTeamCreateProgress(record OwnerActionRecord) bool {
	if !validOwnerActionID(record.ActionID) {
		return false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(record.Payload, &fields); err != nil {
		return false
	}
	decode := func(name string, target any) bool {
		raw, found := fields[name]
		return found && json.Unmarshal(raw, target) == nil
	}
	var version int
	var sessionRoot, fleetPath, configDigest, created string
	var repository TeamRepository
	var fleetData []byte
	if !decode("version", &version) || version != 1 ||
		!decode("session_root", &sessionRoot) || !filepath.IsAbs(sessionRoot) ||
		!decode("fleet_path", &fleetPath) || fleetPath != filepath.Join(sessionRoot, "extensions", "teams", "fleet.json") ||
		!decode("hub_config_sha256", &configDigest) || !decode("repository", &repository) ||
		!decode("fleet_data", &fleetData) || len(fleetData) == 0 || !decode("created", &created) {
		return false
	}
	digest, err := hex.DecodeString(configDigest)
	if err != nil || len(digest) != sha256.Size {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, created); err != nil {
		return false
	}
	request, err := decodeTeamCreatePayload(string(fields["request"]), true)
	return err == nil && request.Mission == "" && repository.Name == request.Repository && filepath.IsAbs(repository.ProjectRoot)
}

func teamCreateFingerprint(q AnswerRequest) (string, error) {
	if q.Action != ActionTeamCreate || q.Text != "" || q.Session != "" || q.Handle != "" || q.Kind != "" || q.Generation != "" ||
		!validOwnerActionID(q.ActionID) || (q.Item == "") != (q.Option == "") {
		return "", errors.New("invalid team.create action")
	}
	request, err := DecodeTeamCreatePayload(q.Payload)
	if err != nil {
		return "", err
	}
	canonical, err := json.Marshal(struct {
		Version int
		Action  string
		Request TeamCreateRequest
	}{ownerActionRecordVersion, q.Action, request})
	if err != nil {
		return "", fmt.Errorf("encode team request fingerprint: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}
