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
	ActionTeamCreate           = "team.create"
	ActionTeamCreatePreview    = "team.create.preview"
	teamCreateSchemaVersion    = 1
	teamCreateSchemaVersionTwo = 2
	teamCreatePayloadMaxBytes  = 16 << 10
)

var teamCreateNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,38}[a-z0-9])?$`)

// TeamCreateCoder names a configured model alias, not a provider argument.
type TeamCreateCoder struct {
	Model string `json:"model"`
}

// TeamCreateSeat is one fully resolved schema-2 participant. Model is a full
// provider model ID, never an alias from one repository's catalog.
type TeamCreateSeat struct {
	Type    string `json:"type"`
	Harness string `json:"harness"`
	Model   string `json:"model"`
}

// TeamCreateRequest is the immutable owner request. Once an action is
// reserved, later edits to any field are a conflict rather than another team.
type TeamCreateRequest struct {
	SchemaVersion int               `json:"schema_version"`
	Name          string            `json:"name"`
	Repository    string            `json:"repository"`
	Mission       string            `json:"mission"`
	Coders        []TeamCreateCoder `json:"coders"`
	Seats         []TeamCreateSeat  `json:"seats,omitempty"`
	Launcher      string            `json:"launcher,omitempty"`
}

// MarshalJSON keeps schema 2 free of the legacy coders key. Schema 1 uses the
// original wire shape, including an explicit empty coder list.
func (r TeamCreateRequest) MarshalJSON() ([]byte, error) {
	if r.SchemaVersion != teamCreateSchemaVersionTwo {
		type schemaOne TeamCreateRequest
		return json.Marshal(schemaOne(r))
	}
	return json.Marshal(struct {
		SchemaVersion int              `json:"schema_version"`
		Name          string           `json:"name"`
		Repository    string           `json:"repository"`
		Mission       string           `json:"mission"`
		Seats         []TeamCreateSeat `json:"seats"`
		Launcher      string           `json:"launcher"`
	}{r.SchemaVersion, r.Name, r.Repository, r.Mission, r.Seats, r.Launcher})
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

// TeamCreateBrowserStart is the confirmed schema-2 browser request. Request
// remains an exact JSON string so replay fingerprints use the previewed bytes.
type TeamCreateBrowserStart struct {
	Version            int    `json:"version"`
	ActionID           string `json:"action_id"`
	PreviewedAt        string `json:"previewed_at"`
	ConfirmationDigest string `json:"confirmation_digest"`
	Request            string `json:"request"`
}

// DecodeTeamCreateBrowserStartPayload decodes only the confirmed browser
// envelope. Ordinary schema-1 and schema-2 creation payloads stay unchanged.
func DecodeTeamCreateBrowserStartPayload(payload string) (TeamCreateBrowserStart, error) {
	var start TeamCreateBrowserStart
	if !utf8.ValidString(payload) || len(payload) > 2*teamCreatePayloadMaxBytes+2048 || !uniqueJSONKeys([]byte(payload)) {
		return start, errors.New("invalid browser team creation")
	}
	decoder := json.NewDecoder(strings.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&start); err != nil {
		return start, errors.New("invalid browser team creation")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return start, errors.New("invalid browser team creation")
	}
	digest, err := hex.DecodeString(start.ConfirmationDigest)
	request, requestErr := DecodeTeamCreatePayload(start.Request)
	if start.Version != 1 || !validOwnerActionID(start.ActionID) || start.PreviewedAt == "" || err != nil || len(digest) != 32 ||
		start.ConfirmationDigest != strings.ToLower(start.ConfirmationDigest) || requestErr != nil || request.SchemaVersion != teamCreateSchemaVersionTwo {
		return TeamCreateBrowserStart{}, errors.New("invalid browser team creation")
	}
	return start, nil
}

// IsTeamCreateBrowserStartPayload reports whether payload is a valid confirmed
// schema-2 browser envelope rather than an ordinary creation request.
func IsTeamCreateBrowserStartPayload(payload string) bool {
	_, err := DecodeTeamCreateBrowserStartPayload(payload)
	return err == nil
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
		case "schema_version", "name", "repository", "mission", "coders", "seats", "launcher":
		default:
			return request, errors.New("invalid team request field")
		}
	}
	if raw, ok := fields["schema_version"]; !ok || json.Unmarshal(raw, &request.SchemaVersion) != nil || request.SchemaVersion != teamCreateSchemaVersion && request.SchemaVersion != teamCreateSchemaVersionTwo {
		return TeamCreateRequest{}, errors.New("unsupported team request schema")
	}
	for name, destination := range map[string]*string{"name": &request.Name, "repository": &request.Repository, "mission": &request.Mission} {
		raw, ok := fields[name]
		if !ok || json.Unmarshal(raw, destination) != nil {
			return TeamCreateRequest{}, errors.New("invalid team request text")
		}
	}
	if request.SchemaVersion == teamCreateSchemaVersion {
		if _, seats := fields["seats"]; seats {
			return TeamCreateRequest{}, errors.New("schema-1 team request cannot carry seats")
		}
		if _, launcher := fields["launcher"]; launcher {
			return TeamCreateRequest{}, errors.New("schema-1 team request cannot carry a launcher")
		}
	} else if _, present := fields["coders"]; present {
		return TeamCreateRequest{}, errors.New("schema-2 team request cannot carry coders")
	}
	rawCoders, present := fields["coders"]
	if request.SchemaVersion == teamCreateSchemaVersion {
		if !present || bytes.Equal(bytes.TrimSpace(rawCoders), []byte("null")) {
			return TeamCreateRequest{}, errors.New("team request coders must be a list")
		}
		var coders []json.RawMessage
		if err := json.Unmarshal(rawCoders, &coders); err != nil || len(coders) > TeamCreateMaxFollowers {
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
	} else if err := decodeTeamCreateSeats(fields, &request); err != nil {
		return TeamCreateRequest{}, err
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

// ValidateBrowserTeamCreateRequest keeps consultant creation on the CLI.
// The browser form has no consultant control or authority preview.
func ValidateBrowserTeamCreateRequest(request TeamCreateRequest) error {
	for _, seat := range request.Seats {
		if seat.Type == "consultant" {
			return errors.New("the New team form cannot add consultants; use amq team new --consultant")
		}
	}
	return nil
}

func decodeTeamCreateSeats(fields map[string]json.RawMessage, request *TeamCreateRequest) error {
	rawSeats, present := fields["seats"]
	if !present || bytes.Equal(bytes.TrimSpace(rawSeats), []byte("null")) {
		return errors.New("schema-2 team request seats must be a list")
	}
	var seats []json.RawMessage
	if err := json.Unmarshal(rawSeats, &seats); err != nil || len(seats) == 0 {
		return errors.New("invalid schema-2 seat list")
	}
	if len(seats) > TeamCreateMaxFollowers+1 {
		return fmt.Errorf("schema-2 team allows at most %d followers, including consultants", TeamCreateMaxFollowers)
	}
	rawLauncher, present := fields["launcher"]
	if !present || json.Unmarshal(rawLauncher, &request.Launcher) != nil || !newTeamAliasPattern.MatchString(request.Launcher) || request.Launcher == "commands" {
		return errors.New("invalid schema-2 launcher")
	}
	request.Seats = make([]TeamCreateSeat, 0, len(seats))
	coderSeen := false
	for i, raw := range seats {
		seatFields, err := teamCreateObject(string(raw))
		if err != nil || len(seatFields) != 3 {
			return errors.New("invalid schema-2 seat fields")
		}
		var seat TeamCreateSeat
		for name, destination := range map[string]*string{"type": &seat.Type, "harness": &seat.Harness, "model": &seat.Model} {
			rawValue, ok := seatFields[name]
			if !ok || json.Unmarshal(rawValue, destination) != nil {
				return errors.New("invalid schema-2 seat text")
			}
		}
		validType := seat.Type == "coder" || seat.Type == "consultant"
		if i == 0 {
			validType = seat.Type == "lead"
		}
		if !validType || seat.Harness != "claude" && seat.Harness != "codex" && seat.Harness != "pi" && seat.Harness != "agy" || !newTeamModelPattern.MatchString(seat.Model) {
			return errors.New("invalid schema-2 seat")
		}
		if seat.Type == "coder" {
			coderSeen = true
		}
		if seat.Type == "consultant" && coderSeen {
			return errors.New("schema-2 seats must be ordered lead, consultants, then coders")
		}
		request.Seats = append(request.Seats, seat)
	}
	return nil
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
	if !decode("version", &version) || version != 1 && version != 2 ||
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
