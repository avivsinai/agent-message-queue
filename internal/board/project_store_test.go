package board

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const fixtureProjectManifest = `{"schema_version":1,"layer":"projects","owns":["extensions/projects/*.json"]}`

type projectTestStore struct {
	store Store
	base  string
	dir   string
}

func newProjectTestStore(t *testing.T) projectTestStore {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "fixture-host")
	if err != nil {
		t.Fatal(err)
	}
	return projectTestStore{store: store, base: base, dir: filepath.Join(base, ProjectDirectory)}
}

func (s projectTestStore) makeDirectory(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.write(t, "manifest.json", fixtureProjectManifest)
	s.write(t, projectTeamsFile, `{"schema_version":1,"teams":[{"team":"core-team","repo_key":"core"},{"team":"outside-team","repo_key":"outside"}]}`)
}

func (s projectTestStore) write(t *testing.T, name, data string) {
	t.Helper()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s projectTestStore) writeRecord(t *testing.T, record ProjectRecord) {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	s.write(t, record.Key+".json", string(data))
}

func fixtureTextPointer(text string) *string { return &text }

func fixtureProjectRecord(key string) ProjectRecord {
	lead, repo, lane := "CORE", "core", "DOCS"
	return ProjectRecord{
		SchemaVersion: 1, Key: key, Title: "Public documentation", Status: "active",
		Lead: &lead, Recorded: true,
		UpdatedAt: "2026-12-08T12:30:00Z",
		Areas: []ProjectArea{
			{Key: "core", Title: "Core documentation", Repo: &repo, Lane: &lane},
			{Key: "catalog", Title: "Examples catalog"},
		},
		Pieces: []ProjectPiece{
			{N: 1, Area: "core", Title: "Publish reference docs", State: "done", PRs: []ProjectPR{{Ref: "example.docs#101", URL: fixtureTextPointer("https://example.invalid/pull/101")}}, Waits: []ProjectWait{}},
			{N: 2, Area: "core", Title: "Review public examples", State: "with_reviewers", PRs: []ProjectPR{{Ref: "example.docs#102", URL: fixtureTextPointer("https://example.invalid/pull/102")}}, Waits: []ProjectWait{}},
			{N: 3, Area: "core", Title: "Prepare the example package", State: "not_started", PRs: []ProjectPR{}, Waits: []ProjectWait{{Kind: "piece", ID: "2"}, {Kind: "task", ID: "T1"}}},
			{N: 4, Area: "core", Title: "Check an example failure", State: "failed", PRs: []ProjectPR{}, Waits: []ProjectWait{}},
			{N: 5, Area: "catalog", Title: "Build the topic list", State: "being_built", PRs: []ProjectPR{{Ref: "example.docs#105"}}, Waits: []ProjectWait{}},
			{N: 6, Area: "catalog", Title: "Resolve an example question", State: "waiting_on_you", PRs: []ProjectPR{}, Waits: []ProjectWait{}},
		},
		Tasks: []ProjectTask{{ID: "T1", Label: "Review example draft", Status: "started"}},
	}
}

func attachTestProjects(t *testing.T, fixture projectTestStore, model *Model) *ProjectSet {
	t.Helper()
	if model == nil {
		model = &Model{}
	}
	fixture.store.AttachProjects(context.Background(), model)
	return model.Projects
}

func requireProjectRefusal(t *testing.T, set *ProjectSet, code string) {
	t.Helper()
	if set == nil || !slices.Contains(set.ErrorCodes, code) {
		t.Fatalf("project error = %+v, want %s", set, code)
	}
	if set.State == "refused" || set.State == "unavailable" {
		if len(set.Projects) != 0 {
			t.Fatal("a set-wide failure retained incomplete projects")
		}
		return
	}
	if set.State != "ready" || len(set.Projects) != 1 {
		t.Fatalf("record error was not isolated = %+v", set)
	}
	project := set.Projects[0]
	if project.ErrorCode != code || project.Why == "" || !project.Recorded ||
		project.Title != "" || project.Status != "" {
		t.Fatalf("record failure = %+v", project)
	}
	if project.Areas == nil || project.Pieces == nil || project.Tasks == nil {
		t.Fatal("record failure contains null collections")
	}
}

func TestProjectSetReadsOrderedRecordsAndTypedJSON(t *testing.T) {
	fixture := newProjectTestStore(t)
	fixture.makeDirectory(t)
	record := fixtureProjectRecord("alpha")
	record.Order = 2
	record.Pieces[0], record.Pieces[1] = record.Pieces[1], record.Pieces[0]
	fixture.writeRecord(t, record)
	later := ProjectRecord{
		SchemaVersion: 1, Key: "zeta", Title: "Completed maintenance", Status: "done", Order: 1,
		UpdatedAt: "2026-12-08T14:30:00+02:00", Recorded: true,
		Areas: []ProjectArea{}, Pieces: []ProjectPiece{}, Tasks: []ProjectTask{},
	}
	fixture.writeRecord(t, later)
	set := attachTestProjects(t, fixture, nil)
	if set.State != "ready" || len(set.Projects) != 2 || set.ErrorCodes == nil {
		t.Fatalf("project set = %+v", set)
	}
	if set.Projects[0].Key != "zeta" || set.Projects[0].Order != 1 ||
		set.Projects[0].UpdatedAt != "2026-12-08T12:30:00Z" {
		t.Fatalf("order or normalized timestamp = %+v", set.Projects)
	}
	if set.Projects[1].Key != "alpha" || set.Projects[1].Pieces[0].N != 2 || set.Projects[1].Pieces[1].N != 1 {
		t.Fatalf("order or piece order changed = %+v", set.Projects)
	}
	data, err := json.Marshal(projectMachineFields(set))
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{`"order":1`, `"state_labels"`, `"teams_recorded":true`, `"task"`, `"updated_at":"2026-12-08T12:30:00Z"`} {
		if !strings.Contains(string(data), wanted) {
			t.Errorf("machine output lacks %q: %s", wanted, data)
		}
	}
	for _, unwanted := range []string{fixture.base, `"dir"`, `"command"`, `"token"`, `"next_step_id"`, `"roadmap"`, `"owner"`, `"revision"`} {
		if strings.Contains(string(data), unwanted) {
			t.Fatalf("machine output includes %q: %s", unwanted, data)
		}
	}
}

func TestProjectTimestampsAcceptSourceForms(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{input: "2026-12-08T14:30+02:00", want: "2026-12-08T12:30:00Z"},
		{input: "2026-12-08T12:30", want: "2026-12-08T12:30:00Z"},
	} {
		if got, ok := normalizeProjectTimestamp(tc.input); !ok || got != tc.want {
			t.Errorf("timestamp %q = %q, %v; want %q", tc.input, got, ok, tc.want)
		}
	}
}

func TestProjectSetAcceptsSourceDefaultsAndKeyCase(t *testing.T) {
	fixture := newProjectTestStore(t)
	fixture.makeDirectory(t)
	record := fixtureProjectRecord("Example_docs")
	record.Status = ""
	record.UpdatedAt = "2026-12-08"
	fixture.writeRecord(t, record)
	set := attachTestProjects(t, fixture, nil)
	if set.State != "ready" || len(set.Projects) != 1 || set.Projects[0].ErrorCode != "" {
		t.Fatalf("source-compatible record = %+v", set)
	}
	if set.Projects[0].Key != "Example_docs" || set.Projects[0].Status != "active" || set.Projects[0].UpdatedAt != "2026-12-08T00:00:00Z" {
		t.Fatalf("key or default status = %+v", set.Projects[0])
	}
}

func TestProjectSetMissingDirectoryIsNotEmptyReadyDirectory(t *testing.T) {
	fixture := newProjectTestStore(t)
	missing := attachTestProjects(t, fixture, nil)
	if missing.State != "empty" || missing.Projects == nil || missing.ErrorCodes == nil {
		t.Fatalf("absent optional directory = %+v", missing)
	}
	fixture.makeDirectory(t)
	empty := attachTestProjects(t, fixture, nil)
	if empty.State != "ready" || len(empty.Projects) != 0 || empty.ErrorCodes == nil {
		t.Fatalf("complete empty directory = %+v", empty)
	}
	// A known atomic temp name is the only entry a reader may ignore.
	fixture.write(t, ".alpha.json.tmp-123", "incomplete")
	afterTemp := attachTestProjects(t, fixture, nil)
	if afterTemp.State != "ready" || len(afterTemp.Projects) != 0 {
		t.Fatalf("ignored atomic tempfile changed the meaningful set: %+v", afterTemp)
	}
}

func TestProjectSetRefusesUnsafeAndMalformedInputs(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		make       func(t *testing.T, fixture projectTestStore)
	}{
		{name: "missing manifest", code: "manifest_missing", make: func(t *testing.T, f projectTestStore) {
			if err := os.MkdirAll(f.dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "invalid manifest", code: "manifest_invalid", make: func(t *testing.T, f projectTestStore) {
			f.write(t, "manifest.json", `{"schema_version":1,"layer":"projects","owns":[]}`)
		}},
		{name: "duplicate JSON key", code: "duplicate_json_key", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			data, _ := json.Marshal(fixtureProjectRecord("alpha"))
			f.write(t, "alpha.json", strings.Replace(string(data), `"key":"alpha"`, `"key":"alpha","key":"alpha"`, 1))
		}},
		{name: "trailing document", code: "invalid_json_document", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			data, _ := json.Marshal(fixtureProjectRecord("alpha"))
			f.write(t, "alpha.json", string(data)+"{}")
		}},
		{name: "unsupported version", code: "unsupported_schema_version", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			record := fixtureProjectRecord("alpha")
			record.SchemaVersion = 2
			f.writeRecord(t, record)
		}},
		{name: "blocked is not a project status", code: "invalid_record", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			record := fixtureProjectRecord("alpha")
			record.Status = "blocked"
			f.writeRecord(t, record)
		}},
		{name: "piece names an unknown area", code: "invalid_record", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			record := fixtureProjectRecord("alpha")
			record.Pieces[0].Area = "unlisted"
			f.writeRecord(t, record)
		}},
		{name: "duplicate piece number", code: "invalid_record", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			record := fixtureProjectRecord("alpha")
			record.Pieces[1].N = record.Pieces[0].N
			f.writeRecord(t, record)
		}},
		{name: "invalid piece state", code: "invalid_record", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			record := fixtureProjectRecord("alpha")
			record.Pieces[0].State = "waiting"
			f.writeRecord(t, record)
		}},
		{name: "insecure PR URL", code: "invalid_record", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			record := fixtureProjectRecord("alpha")
			record.Pieces[0].PRs[0].URL = fixtureTextPointer("http://example.invalid/pull/101")
			f.writeRecord(t, record)
		}},
		{name: "wait names an unknown piece", code: "invalid_record", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			record := fixtureProjectRecord("alpha")
			record.Pieces[2].Waits = []ProjectWait{{Kind: "piece", ID: "999"}}
			f.writeRecord(t, record)
		}},
		{name: "raw owner task wait kind is not public", code: "invalid_record", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			record := fixtureProjectRecord("alpha")
			record.Pieces[2].Waits = []ProjectWait{{Kind: "owner_task", ID: "T1"}}
			f.writeRecord(t, record)
		}},
		{name: "control in title", code: "invalid_record", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			record := fixtureProjectRecord("alpha")
			record.Title = "untrusted\nmetadata"
			f.writeRecord(t, record)
		}},
		{name: "invalid source timestamp", code: "invalid_record", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			record := fixtureProjectRecord("alpha")
			record.UpdatedAt = "12/08/2026"
			f.writeRecord(t, record)
		}},
		{name: "file id mismatch", code: "invalid_record", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			record := fixtureProjectRecord("alpha")
			data, _ := json.Marshal(record)
			f.write(t, "beta.json", string(data))
		}},
		{name: "oversize project", code: "file_too_large", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			f.write(t, "alpha.json", strings.Repeat(" ", projectFileLimit+1))
		}},
		{name: "non-regular file", code: "non_regular_file", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			if err := os.Mkdir(filepath.Join(f.dir, "alpha.json"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "invalid filename", code: "invalid_filename", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			f.write(t, "invalid.Name", "{}")
		}},
		{name: "temporary suffix needs digits", code: "invalid_filename", make: func(t *testing.T, f projectTestStore) {
			f.makeDirectory(t)
			f.write(t, ".alpha.json.tmp-", "{}")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newProjectTestStore(t)
			tc.make(t, fixture)
			m := Model{Roster: []RosterSession{{Session: "session-a", Agents: []RosterAgent{{RosterEntry: RosterEntry{Handle: "worker", ValidHandle: true}}}}}}
			set := attachTestProjects(t, fixture, &m)
			requireProjectRefusal(t, set, tc.code)
			data, err := json.Marshal(projectMachineFields(set))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), fixture.base) {
				t.Fatalf("refusal leaks a filesystem path: %s", data)
			}
		})
	}
}

func TestProjectSetRefusesSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture requires symlink creation")
	}
	t.Run("record", func(t *testing.T) {
		f := newProjectTestStore(t)
		f.makeDirectory(t)
		outside := t.TempDir()
		target := filepath.Join(outside, "alpha.json")
		if err := os.WriteFile(target, []byte(`{"outside":"never read"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(f.dir, "alpha.json")); err != nil {
			t.Fatal(err)
		}
		set := attachTestProjects(t, f, nil)
		requireProjectRefusal(t, set, "non_regular_file")
		data, err := json.Marshal(projectMachineFields(set))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), outside) || strings.Contains(string(data), "never read") {
			t.Fatalf("symlink data was read: %s", data)
		}
	})
	t.Run("directory", func(t *testing.T) {
		f := newProjectTestStore(t)
		if err := os.MkdirAll(filepath.Dir(f.dir), 0o700); err != nil {
			t.Fatal(err)
		}
		actual := filepath.Join(f.base, "actual-projects")
		if err := os.MkdirAll(actual, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(actual, f.dir); err != nil {
			t.Fatal(err)
		}
		requireProjectRefusal(t, attachTestProjects(t, f, nil), "non_regular_directory")
	})
}

func TestProjectSetReadBounds(t *testing.T) {
	t.Run("too many projects", func(t *testing.T) {
		f := newProjectTestStore(t)
		f.makeDirectory(t)
		for i := 0; i < projectLimit+1; i++ {
			record := ProjectRecord{SchemaVersion: 1, Key: fmt.Sprintf("p%02d", i), Title: "Fixture project", Status: "active", UpdatedAt: "2026-12-08T12:00:00Z", Areas: []ProjectArea{}, Pieces: []ProjectPiece{}, Tasks: []ProjectTask{}}
			f.writeRecord(t, record)
		}
		requireProjectRefusal(t, attachTestProjects(t, f, nil), "project_limit")
	})
	t.Run("too many entries", func(t *testing.T) {
		f := newProjectTestStore(t)
		f.makeDirectory(t)
		for i := 0; i < projectEntryLimit; i++ {
			f.write(t, fmt.Sprintf(".alpha.json.tmp-%03d", i), "temporary")
		}
		requireProjectRefusal(t, attachTestProjects(t, f, nil), "entry_limit")
	})
}

func TestProjectSetKeepsAValidRecordBesideAnInvalidRecord(t *testing.T) {
	fixture := newProjectTestStore(t)
	fixture.makeDirectory(t)
	bad := fixtureProjectRecord("alpha")
	bad.Pieces[0].Area = "unlisted"
	fixture.writeRecord(t, bad)
	good := fixtureProjectRecord("beta")
	fixture.writeRecord(t, good)
	set := attachTestProjects(t, fixture, nil)
	if set.State != "ready" || len(set.Projects) != 2 || set.Projects[0].ErrorCode != "invalid_record" || set.Projects[0].Key != "alpha" {
		t.Fatalf("invalid record was not isolated: %+v", set)
	}
	if set.Projects[1].Key != "beta" || set.Projects[1].Title != good.Title || set.Projects[1].ErrorCode != "" {
		t.Fatalf("healthy record was discarded: %+v", set.Projects[1])
	}
}

func TestProjectTeamAvailabilityIsExplicit(t *testing.T) {
	fixture := newProjectTestStore(t)
	fixture.makeDirectory(t)
	set := attachTestProjects(t, fixture, nil)
	if !set.TeamsRecorded || len(set.Teams) != 2 || len(set.ErrorCodes) != 0 {
		t.Fatalf("valid team records = %+v", set)
	}
	if err := os.Remove(filepath.Join(fixture.dir, projectTeamsFile)); err != nil {
		t.Fatal(err)
	}
	set = attachTestProjects(t, fixture, nil)
	if set.TeamsRecorded || len(set.Teams) != 0 || set.TeamsError != "" || len(set.ErrorCodes) != 0 {
		t.Fatalf("absent optional team records look validated = %+v", set)
	}
	fixture.write(t, projectTeamsFile, "not JSON")
	set = attachTestProjects(t, fixture, nil)
	if set.TeamsRecorded || set.TeamsError != "invalid_team_record" || !slices.Contains(set.ErrorCodes, "team_records_unavailable") {
		t.Fatalf("invalid team records look validated = %+v", set)
	}
	if len(set.Projects) != 0 || set.State != "ready" {
		t.Fatalf("team failure hid valid project records: %+v", set)
	}
}

func TestProjectDigestIsStableAcrossDirectories(t *testing.T) {
	first, second := newProjectTestStore(t), newProjectTestStore(t)
	for _, fixture := range []projectTestStore{second, first} {
		fixture.makeDirectory(t)
		fixture.writeRecord(t, fixtureProjectRecord("alpha"))
	}
	one := first.store.ReadProjectsDigest(context.Background())
	two := second.store.ReadProjectsDigest(context.Background())
	if len(one) != 64 || one != two {
		t.Fatalf("digest depends on root or enumeration order: %q != %q", one, two)
	}
	record := fixtureProjectRecord("alpha")
	record.Title = "Updated examples"
	first.writeRecord(t, record)
	if first.store.ReadProjectsDigest(context.Background()) == one {
		t.Fatal("a project record change did not change the digest")
	}
	if second.store.ReadProjectsDigest(context.Background()) != two {
		t.Fatal("an unrelated root was not isolated")
	}
}

func TestAttachProjectsRefusesAnUnmatchedRootAndKeepsExistingData(t *testing.T) {
	f := newProjectTestStore(t)
	store := Store{BaseRoot: f.base, BaseRootID: "unmatched-identity"}
	m := Model{}
	store.AttachProjects(context.Background(), &m)
	requireProjectRefusal(t, m.Projects, "root_unavailable")
	if store.ReadProjectsDigest(context.Background()) != emptyProjectSet("unavailable", "root_unavailable").digest {
		t.Fatal("digest skipped canonical-root validation")
	}
	existing := &ProjectSet{SchemaVersion: 1, State: "ready", Projects: []Project{}, ErrorCodes: []string{}}
	m = Model{Projects: existing}
	f.store.AttachProjects(context.Background(), &m)
	if m.Projects != existing {
		t.Fatal("an attached set was read again")
	}
}
