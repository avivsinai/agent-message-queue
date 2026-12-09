package board

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	projectSchemaVersion = 1
	// ProjectDirectory is the canonical companion location below Store.BaseRoot.
	ProjectDirectory  = "extensions/projects"
	projectTeamsFile  = "_teams.json"
	projectFileLimit  = 256 << 10
	manifestFileLimit = 16 << 10
	projectLimit      = 64
	projectEntryLimit = 128
	projectTextLimit  = 4096
)

var (
	projectLocalID  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	projectAreaID   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	projectLane     = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,7}$`)
	projectTaskID   = regexp.MustCompile(`^T[0-9]+$`)
	projectTicket   = regexp.MustCompile(`^W[0-9]+$`)
	projectQuestion = regexp.MustCompile(`^N[0-9]+$`)
	projectPRRef    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*#[0-9]+$`)
)

// ProjectSet is the board-only companion projection. No queue or routing
// record is interpreted to build it. An absent directory is distinct from a
// complete directory with no records and from a refused read.
type ProjectSet struct {
	SchemaVersion int               `json:"schema_version"`
	State         string            `json:"state"`
	StateLabels   map[string]string `json:"state_labels"`
	Projects      []Project         `json:"projects"`
	Teams         []ProjectTeam     `json:"teams"`
	TeamsRecorded bool              `json:"teams_recorded"`
	TeamsError    string            `json:"teams_error_code,omitempty"`
	ErrorCodes    []string          `json:"error_codes"`

	digest      string
	teamsByRepo map[string][]ProjectTeam
}

// ProjectRecord is one self-contained v1 companion record on disk.
type ProjectRecord struct {
	SchemaVersion int            `json:"schema_version"`
	Key           string         `json:"key"`
	Title         string         `json:"title,omitempty"`
	Status        string         `json:"status,omitempty"`
	Lead          *string        `json:"lead"`
	Order         int            `json:"order,omitempty"`
	Why           string         `json:"why"`
	Recorded      bool           `json:"recorded"`
	Areas         []ProjectArea  `json:"areas"`
	Pieces        []ProjectPiece `json:"pieces"`
	Tasks         []ProjectTask  `json:"tasks"`
	UpdatedAt     string         `json:"updated_at"`
}

// Project adds derived workflow information and a per-record read failure.
type Project struct {
	ProjectRecord
	ErrorCode string `json:"error_code,omitempty"`
}

type ProjectArea struct {
	Key   string  `json:"key"`
	Title string  `json:"title"`
	Repo  *string `json:"repo"`
	Lane  *string `json:"lane"`
}

type ProjectPiece struct {
	N     int           `json:"n"`
	Area  string        `json:"area"`
	Title string        `json:"title"`
	State string        `json:"state"`
	PRs   []ProjectPR   `json:"prs"`
	Waits []ProjectWait `json:"waits"`
}

type ProjectPR struct {
	Ref string  `json:"ref"`
	URL *string `json:"url"`
}

type ProjectWait struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type ProjectTask struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Status string `json:"status"`
}

// ProjectTeam is the public team/repo join. It intentionally excludes
// checkout paths, session IDs, and role or model inferences.
type ProjectTeam struct {
	Team    string `json:"team"`
	RepoKey string `json:"repo_key"`
}

func projectMachineFields(p *ProjectSet) map[string]any {
	if p == nil {
		p = emptyProjectSet("unavailable", "not_loaded")
	}
	out := map[string]any{"schema_version": p.SchemaVersion, "state": p.State}
	out["state_labels"] = projectStateLabels()
	out["projects"] = append(make([]Project, 0, len(p.Projects)), p.Projects...)
	out["teams"] = append(make([]ProjectTeam, 0, len(p.Teams)), p.Teams...)
	out["teams_recorded"] = p.TeamsRecorded
	if p.TeamsError != "" {
		out["teams_error_code"] = p.TeamsError
	}
	out["error_codes"] = append(make([]string, 0, len(p.ErrorCodes)), p.ErrorCodes...)
	return out
}

func emptyProjectSet(state string, codes ...string) *ProjectSet {
	return &ProjectSet{SchemaVersion: projectSchemaVersion, State: state, StateLabels: projectStateLabels(), Projects: make([]Project, 0), Teams: make([]ProjectTeam, 0), ErrorCodes: append(make([]string, 0, len(codes)), codes...), digest: digestProjectText(state + ":" + strings.Join(codes, ","))}
}

func projectStateLabels() map[string]string {
	// These are public piece labels, in the canonical enum. Map serialization
	// order is not presentation order; the HTML columns are defined separately.
	return map[string]string{
		"not_started": "not started", "being_built": "being built",
		"waiting_on_you": "waiting on you", "with_reviewers": "PR open",
		"done": "done", "failed": "failed",
	}
}

func (s Store) attachProjects(ctx context.Context, m *Model) {
	if m.Projects != nil {
		return
	}
	if err := s.validateIdentity(ctx); err != nil {
		m.Projects = emptyProjectSet("unavailable", "root_unavailable")
		return
	}
	m.Projects = readProjectSet(ctx, s.BaseRoot)
}

// AttachProjects adds optional companion data to an already projected
// snapshot. Only the canonical publication root is used.
func (s Snapshot) AttachProjects(ctx context.Context, m *Model) {
	if m.Projects != nil {
		return
	}
	store, err := NewStore(s.BaseRoot, s.BaseRootID, s.HostID)
	if err != nil {
		m.Projects = emptyProjectSet("unavailable", "root_unavailable")
		return
	}
	store.attachProjects(ctx, m)
}

// AttachProjects reads the canonical companion record set once for this model
// refresh. Failure is typed and local to Projects; other views remain usable.
func (s Store) AttachProjects(ctx context.Context, m *Model) { s.attachProjects(ctx, m) }

type projectFile struct {
	name     string
	data     []byte
	readCode string
}

// projectReadHash writes name boundaries as well as bytes: concatenated file
// records must not produce the same digest under two directory layouts.
func projectReadHash(h hash.Hash, name string, data []byte) {
	_, _ = fmt.Fprintf(h, "%d:%s:", len(name), name)
	_, _ = h.Write(data)
	_, _ = h.Write([]byte{0})
}

func digestProjectText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// ReadProjectsDigest identifies the optional metadata for an acquisition.
// The digest is not a project record and contains no identifiers or paths.
func (s Store) ReadProjectsDigest(ctx context.Context) string {
	if err := s.validateIdentity(ctx); err != nil {
		return emptyProjectSet("unavailable", "root_unavailable").digest
	}
	set := readProjectSet(ctx, s.BaseRoot)
	return set.digest
}

type projectReader struct {
	root  *os.Root
	files *fsq.DeliveryRoot
}

func openProjectReader(baseRoot string) (*projectReader, error) {
	root, err := os.OpenRoot(baseRoot)
	if err != nil {
		return nil, err
	}
	rootInfo, err := root.Stat(".")
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	identity, err := fsq.SnapshotDeliveryRoot(baseRoot)
	if err != nil || !os.SameFile(rootInfo, identity.FileInfo()) {
		_ = root.Close()
		if err == nil {
			err = fs.ErrPermission
		}
		return nil, err
	}
	files, err := fsq.OpenDeliveryRoot(baseRoot, identity)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	return &projectReader{root: root, files: files}, nil
}

func (r *projectReader) Close() {
	_ = r.root.Close()
	_ = r.files.Close()
}

func readProjectSet(ctx context.Context, baseRoot string) *ProjectSet {
	set := emptyProjectSet("ready")
	h := sha256.New()
	set.digest = ""
	defer func() {
		set.digest = digestProjectText(set.State + ":" + strings.Join(set.ErrorCodes, ",") + ":" + hex.EncodeToString(h.Sum(nil)))
	}()
	if ctx.Err() != nil {
		return emptyProjectSet("unavailable", "read_interrupted")
	}
	reader, err := openProjectReader(baseRoot)
	if err != nil {
		return emptyProjectSet("unavailable", "root_unavailable")
	}
	defer reader.Close()
	var directoryInfo fs.FileInfo
	for _, component := range []string{"extensions", ProjectDirectory} {
		info, err := reader.root.Lstat(component)
		if errors.Is(err, fs.ErrNotExist) {
			return emptyProjectSet("empty")
		}
		if err != nil {
			return emptyProjectSet("unavailable", "root_unavailable")
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return emptyProjectSet("refused", "non_regular_directory")
		}
		directoryInfo = info
	}
	dir, err := reader.root.Open(ProjectDirectory)
	if err != nil {
		return emptyProjectSet("unavailable", "read_failed")
	}
	defer func() { _ = dir.Close() }()
	openedInfo, err := dir.Stat()
	if err != nil || !os.SameFile(directoryInfo, openedInfo) {
		return emptyProjectSet("refused", "non_regular_directory")
	}
	files := make([]projectFile, 0, projectLimit+2)
	haveManifest := false
	manifestCode := ""
	nProjects := 0
	for entries := 0; ; {
		batch, readErr := dir.ReadDir(16)
		for _, entry := range batch {
			entries++
			if entries > projectEntryLimit {
				return emptyProjectSet("refused", "entry_limit")
			}
			name := entry.Name()
			if projectAtomicTemp(name) {
				continue
			}
			if name != "manifest.json" && name != projectTeamsFile &&
				(!strings.HasSuffix(name, ".json") || !projectLocalID.MatchString(strings.TrimSuffix(name, ".json"))) {
				return emptyProjectSet("refused", "invalid_filename")
			}
			file := projectFile{name: name}
			info, err := reader.root.Lstat(path.Join(ProjectDirectory, name))
			if err != nil {
				file.readCode = "read_failed"
			} else if !info.Mode().IsRegular() {
				file.readCode = "non_regular_file"
			} else {
				limit := int64(projectFileLimit)
				if name == "manifest.json" {
					limit = manifestFileLimit
				}
				file.data, file.readCode = readProjectFile(ctx, reader.files, name, limit)
			}
			if file.readCode == "read_interrupted" || ctx.Err() != nil {
				return emptyProjectSet("unavailable", "read_interrupted")
			}
			if name == "manifest.json" {
				haveManifest = true
				manifestCode = file.readCode
			} else if name != projectTeamsFile {
				nProjects++
				if nProjects > projectLimit {
					return emptyProjectSet("refused", "project_limit")
				}
			}
			files = append(files, file)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return emptyProjectSet("unavailable", "read_failed")
		}
	}
	slices.SortFunc(files, func(a, b projectFile) int { return strings.Compare(a.name, b.name) })
	for _, file := range files {
		projectReadHash(h, file.name, file.data)
		if file.readCode != "" {
			projectReadHash(h, "availability:"+file.name, []byte(file.readCode))
		}
	}
	if ctx.Err() != nil {
		return emptyProjectSet("unavailable", "read_interrupted")
	}
	if !haveManifest {
		return emptyProjectSet("refused", "manifest_missing")
	}
	if manifestCode != "" {
		return emptyProjectSet("unavailable", manifestCode)
	}
	for _, file := range files {
		switch file.name {
		case "manifest.json":
			if err := decodeProjectManifest(file.data); err != nil {
				return emptyProjectSet("refused", "manifest_invalid")
			}
			continue
		case projectTeamsFile:
			set.TeamsError = file.readCode
			if set.TeamsError == "" {
				var document struct {
					SchemaVersion int           `json:"schema_version"`
					Teams         []ProjectTeam `json:"teams"`
				}
				if err := decodeProjectJSON(file.data, &document); err != nil {
					set.TeamsError = "invalid_team_record"
				} else if err := validateProjectTeams(document.SchemaVersion, document.Teams); err != nil {
					set.TeamsError = "invalid_team_record"
				} else {
					set.Teams = document.Teams
					set.TeamsRecorded = true
					set.teamsByRepo = indexProjectTeams(document.Teams)
				}
			}
			if !set.TeamsRecorded {
				appendProjectErrorCode(set, "team_records_unavailable")
			}
			continue
		}
		key := strings.TrimSuffix(file.name, ".json")
		var record ProjectRecord
		code := file.readCode
		if code == "" {
			if err := decodeProjectJSON(file.data, &record); err != nil {
				code = projectDecodeCode(err)
			} else if record.SchemaVersion != projectSchemaVersion {
				code = "unsupported_schema_version"
			}
		}
		if code == "" && record.Status == "" {
			record.Status = "active"
		}
		if code == "" {
			normalized, ok := normalizeProjectTimestamp(record.UpdatedAt)
			if !ok {
				code = "invalid_record"
			} else {
				record.UpdatedAt = normalized
				if err := validateProject(record, key); err != nil {
					code = err.Error()
				}
			}
		}
		if code != "" {
			set.Projects = append(set.Projects, failedProject(key, code))
			appendProjectErrorCode(set, code)
			continue
		}
		set.Projects = append(set.Projects, Project{ProjectRecord: record})
	}
	slices.SortFunc(set.Projects, func(a, b Project) int {
		if a.Order < b.Order {
			return -1
		}
		if a.Order > b.Order {
			return 1
		}
		return strings.Compare(a.Key, b.Key)
	})
	return set
}

func appendProjectErrorCode(set *ProjectSet, code string) {
	if !slices.Contains(set.ErrorCodes, code) {
		set.ErrorCodes = append(set.ErrorCodes, code)
	}
}

func failedProject(key, code string) Project {
	return Project{
		ProjectRecord: ProjectRecord{
			SchemaVersion: projectSchemaVersion, Key: key, Recorded: true,
			Why:   "the project record is unavailable (" + code + ")",
			Areas: make([]ProjectArea, 0), Pieces: make([]ProjectPiece, 0),
			Tasks: make([]ProjectTask, 0),
		},
		ErrorCode: code,
	}
}

func projectAtomicTemp(name string) bool {
	if !strings.HasPrefix(name, ".") {
		return false
	}
	base, suffix, ok := strings.Cut(strings.TrimPrefix(name, "."), ".tmp-")
	return ok && base != "" && suffix != "" && strings.Trim(suffix, "0123456789") == "" &&
		(base == "manifest.json" || base == projectTeamsFile ||
			(strings.HasSuffix(base, ".json") && projectLocalID.MatchString(strings.TrimSuffix(base, ".json"))))
}

func readProjectFile(ctx context.Context, root *fsq.DeliveryRoot, name string, limit int64) ([]byte, string) {
	file, _, err := root.OpenRegularNoFollow(path.Join(ProjectDirectory, name))
	if err != nil {
		return nil, "read_failed"
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, "read_failed"
	}
	if int64(len(data)) > limit {
		return nil, "file_too_large"
	}
	if ctx.Err() != nil {
		return nil, "read_interrupted"
	}
	return data, ""
}

func validateProjectTeams(schema int, teams []ProjectTeam) error {
	if schema != projectSchemaVersion || teams == nil {
		return errors.New("invalid team records")
	}
	seen := make(map[string]bool, len(teams))
	for _, team := range teams {
		if !validProjectText(team.Team) || seen[team.Team] ||
			(team.RepoKey != "" && !projectAreaID.MatchString(team.RepoKey)) {
			return errors.New("invalid team record")
		}
		seen[team.Team] = true
	}
	return nil
}

func decodeProjectManifest(data []byte) error {
	var manifest struct {
		SchemaVersion int      `json:"schema_version"`
		Layer         string   `json:"layer"`
		Owns          []string `json:"owns"`
	}
	if err := decodeProjectJSON(data, &manifest); err != nil {
		return err
	}
	if manifest.SchemaVersion != projectSchemaVersion || manifest.Layer != "projects" ||
		!slices.Equal(manifest.Owns, []string{"extensions/projects/*.json"}) {
		return errors.New("invalid project manifest")
	}
	return nil
}

func validateProject(p ProjectRecord, filenameKey string) error {
	if p.Key != filenameKey || !projectLocalID.MatchString(p.Key) {
		return errors.New("invalid_record")
	}
	switch p.Status {
	case "active", "paused", "done", "dropped":
	default:
		return errors.New("invalid_record")
	}
	if !validProjectText(p.Title) || (p.Why != "" && !validProjectText(p.Why)) ||
		(p.Lead != nil && !projectLane.MatchString(*p.Lead)) ||
		(p.Areas == nil) || (p.Pieces == nil) || (p.Tasks == nil) {
		return errors.New("invalid_record")
	}
	areas := make(map[string]bool, len(p.Areas))
	for _, area := range p.Areas {
		if !projectAreaID.MatchString(area.Key) || areas[area.Key] || !validProjectText(area.Title) ||
			(area.Repo != nil && *area.Repo != "" && !projectAreaID.MatchString(*area.Repo)) ||
			(area.Lane != nil && *area.Lane != "" && !projectLane.MatchString(*area.Lane)) {
			return errors.New("invalid_record")
		}
		areas[area.Key] = true
	}
	pieceIDs := make(map[int]bool, len(p.Pieces))
	taskIDs := make(map[string]bool, len(p.Tasks))
	for _, task := range p.Tasks {
		if !projectTaskID.MatchString(task.ID) || taskIDs[task.ID] || !validProjectText(task.Label) ||
			(task.Status != "to_do" && task.Status != "started") {
			return errors.New("invalid_record")
		}
		taskIDs[task.ID] = true
	}
	stateLabels := projectStateLabels()
	for _, piece := range p.Pieces {
		if piece.N < 1 || pieceIDs[piece.N] || !areas[piece.Area] || !validProjectText(piece.Title) ||
			stateLabels[piece.State] == "" || piece.PRs == nil || piece.Waits == nil {
			return errors.New("invalid_record")
		}
		pieceIDs[piece.N] = true
		prRefs := make(map[string]bool, len(piece.PRs))
		for _, pr := range piece.PRs {
			if !projectPRRef.MatchString(pr.Ref) || prRefs[pr.Ref] || !validProjectPRURL(pr.URL) {
				return errors.New("invalid_record")
			}
			prRefs[pr.Ref] = true
		}
	}
	for _, piece := range p.Pieces {
		for _, wait := range piece.Waits {
			if !validProjectWait(wait, piece.N, pieceIDs, taskIDs) {
				return errors.New("invalid_record")
			}
		}
	}
	return nil
}

func validProjectWait(wait ProjectWait, self int, pieces map[int]bool, tasks map[string]bool) bool {
	if !validProjectText(wait.ID) {
		return false
	}
	switch wait.Kind {
	case "piece":
		n, err := strconv.Atoi(wait.ID)
		return err == nil && n > 0 && n != self && pieces[n]
	case "task":
		return tasks[wait.ID]
	case "ticket":
		return projectTicket.MatchString(wait.ID)
	case "question":
		return projectQuestion.MatchString(wait.ID)
	case "ref", "build":
		return true
	default:
		return false
	}
}

func validProjectPRURL(value *string) bool {
	if value == nil {
		return true
	}
	if !validProjectText(*value) {
		return false
	}
	parsed, err := url.Parse(*value)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil
}

func validProjectText(text string) bool {
	if strings.TrimSpace(text) == "" || len([]byte(text)) > projectTextLimit || !utf8.ValidString(text) {
		return false
	}
	return !strings.ContainsFunc(text, unicode.IsControl)
}

func normalizeProjectTimestamp(value string) (string, bool) {
	if value == "" {
		return "", false
	}
	var moment time.Time
	var err error
	if strings.Contains(value, "T") {
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05.999999999", "2006-01-02T15:04"} {
			moment, err = time.ParseInLocation(layout, value, time.UTC)
			if err == nil {
				break
			}
		}
	} else {
		moment, err = time.Parse(time.DateOnly, value)
	}
	if err != nil {
		return "", false
	}
	return moment.UTC().Format(time.RFC3339), true
}

var errProjectDuplicateKey = errors.New("duplicate_json_key")

func projectDecodeCode(err error) string {
	if errors.Is(err, errProjectDuplicateKey) {
		return errProjectDuplicateKey.Error()
	}
	return "invalid_json_document"
}

func decodeProjectJSON(data []byte, target any) error {
	if !utf8.Valid(data) {
		return errors.New("invalid JSON encoding")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := scanProjectJSONValue(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("want one complete JSON document")
	}
	decoder = json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	return nil
}

// scanProjectJSONValue walks every nested object for duplicate keys.
// encoding/json otherwise keeps only the last duplicate key.
func scanProjectJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]bool)
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("invalid JSON object key")
			}
			if seen[key] {
				return errProjectDuplicateKey
			}
			seen[key] = true
			if err := scanProjectJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := scanProjectJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	default:
		return errors.New("invalid JSON delimiter")
	}
}
