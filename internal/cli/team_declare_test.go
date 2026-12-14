package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

type teamDeclareFixture struct {
	base string
	root string
	repo string
}

func newTeamDeclareFixture(t *testing.T) *teamDeclareFixture {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "alpha")
	for _, path := range []string{base, root} {
		if err := fsq.EnsureRootDirs(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.WriteConfig(filepath.Join(base, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"hub"}}, false); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1, Agents: []string{"director", "writer", "other"}}, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, reservedHumanHandle)
	t.Setenv(envRoot, base)
	t.Setenv(envBaseRoot, base)
	repo := filepath.Join(filepath.Dir(base), "repository")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	repo = resolved
	if output, err := exec.Command("git", "init", "--quiet", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	fixture := &teamDeclareFixture{base: base, root: root, repo: repo}
	fixture.publish(t, "director", "claude", "lead", "opus", repo)
	fixture.publish(t, "writer", "codex", "coder", "gpt-astra", repo)
	return fixture
}

func (f *teamDeclareFixture) publish(t *testing.T, handle, program, role, model, cwd string) {
	t.Helper()
	publishDeclaredIdentity(t, f.root, handle, program, role, model, cwd)
}

func publishDeclaredIdentity(t *testing.T, rootPath, handle, program, role, model, cwd string) {
	t.Helper()
	if err := fsq.EnsureAgentDirs(rootPath, handle); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	record := agentidentity.New(handle, program, "", time.Now())
	record.Launch = &agentidentity.LaunchFacts{Role: role, Model: model, Cwd: cwd}
	if err := agentidentity.Publish(root, record); err != nil {
		t.Fatal(err)
	}
}

func (f *teamDeclareFixture) args() []string {
	return []string{"--lead", "director=opus", "--coder", "writer=gpt-astra", "alpha"}
}

func (f *teamDeclareFixture) recordPath() string {
	return filepath.Join(f.base, "extensions", "amq-team", "teams", "alpha.json")
}

func (f *teamDeclareFixture) requireNoRecord(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(f.recordPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused declaration wrote a record: %v", err)
	}
}

func runDeclaredTeam(t *testing.T, args []string) (string, error) {
	t.Helper()
	return captureStdout(t, func() error { return runTeam(append([]string{"declare"}, args...)) })
}

func TestTeamDeclareUsesLiveFactsAndStartsHistoryAtDeclaration(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	fixture.publish(t, "director", "pi", "lead", "provider/model:high", fixture.repo)
	before := time.Now().UTC().Add(-time.Second)
	out, err := runDeclaredTeam(t, []string{"--json", "--lead", "director=provider/model:high", "--coder", "writer=gpt-astra", "alpha"})
	after := time.Now().UTC().Add(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(out), &result); err != nil || result["action"] != "declared" || result["origin"] != team.OriginDeclared {
		t.Fatalf("declare result = %s, error=%v", out, err)
	}
	record, err := team.ReadRecord(fixture.base, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if record.Name != "alpha" || record.Session != "alpha" || record.Origin != team.OriginDeclared || record.SubjectDigest != "" || record.Repo != fixture.repo {
		t.Fatalf("declared record = %+v", record)
	}
	if record.Lead.Program != "pi" || record.Lead.Model != "provider/model:high" || record.Lead.Worktree != fixture.repo || record.Coders[0].Program != "codex" {
		t.Fatalf("declared seat facts = lead=%+v coders=%+v", record.Lead, record.Coders)
	}
	created, err := time.Parse(time.RFC3339, record.CreatedUTC)
	if err != nil || created.Before(before) || created.After(after) {
		t.Fatalf("declaration time = %s, want within [%s, %s]", record.CreatedUTC, before, after)
	}
	for _, seat := range append([]team.Seat{record.Lead}, record.Coders...) {
		if len(seat.Models) != 1 || seat.Models[0].Since != record.CreatedUTC || seat.Models[0].Model != seat.Model {
			t.Errorf("initial model history = %+v", seat.Models)
		}
		if model, ok := team.ModelAt(seat, created.Add(-time.Second)); ok || model != "" {
			t.Errorf("model was backdated: %q, %v", model, ok)
		}
	}
}

func TestTeamDeclareAcceptsCompleteFallbackFactsWithoutIdentity(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	_, err := runDeclaredTeam(t, []string{"--lead", "other=opus", "--program", "other=claude", "--worktree", "other=" + fixture.repo, "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	record, err := team.ReadRecord(fixture.base, "alpha")
	if err != nil || record.Lead.Program != "claude" || record.Lead.Worktree != fixture.repo {
		t.Fatalf("fallback declaration = %+v, error=%v", record, err)
	}
}

func TestTeamDeclareRequiresMissingWorktree(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	fixture.publish(t, "director", "claude", "lead", "opus", "")
	_, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "alpha"})
	if err == nil || !strings.Contains(err.Error(), "worktree") || !strings.Contains(err.Error(), "director") {
		t.Fatalf("missing worktree error = %v", err)
	}
	fixture.requireNoRecord(t)
}

func TestTeamDeclareRefusesIdentityConflicts(t *testing.T) {
	for _, test := range []struct {
		name  string
		role  string
		model string
		extra []string
		want  string
	}{
		{name: "model", model: "sonnet", want: "model"},
		{name: "program", extra: []string{"--program", "director=codex"}, want: "program"},
		{name: "lead has coder role", role: "coder", want: "role"},
		{name: "coordinator role", role: "coordinator", want: "role"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTeamDeclareFixture(t)
			role, model := test.role, test.model
			if role == "" {
				role = "lead"
			}
			if model == "" {
				model = "opus"
			}
			fixture.publish(t, "director", "claude", role, model, fixture.repo)
			args := append([]string{"--lead", "director=opus"}, test.extra...)
			args = append(args, "alpha")
			_, err := runDeclaredTeam(t, args)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("identity conflict error = %v, want field %s", err, test.want)
			}
			fixture.requireNoRecord(t)
		})
	}
	t.Run("worktree", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		_, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "--worktree", "director=" + t.TempDir(), "alpha"})
		if err == nil || !strings.Contains(err.Error(), "worktree for handle director conflicts with its live identity") {
			t.Fatalf("worktree conflict error = %v", err)
		}
		fixture.requireNoRecord(t)
	})
}

func TestTeamDeclareRefusesCoderRoleConflicts(t *testing.T) {
	for _, role := range []string{"coordinator", "lead", "consultant"} {
		t.Run(role, func(t *testing.T) {
			fixture := newTeamDeclareFixture(t)
			fixture.publish(t, "writer", "codex", role, "gpt-astra", fixture.repo)
			_, err := runDeclaredTeam(t, fixture.args())
			if err == nil || !strings.Contains(err.Error(), "role") || !strings.Contains(err.Error(), "writer") {
				t.Fatalf("coder role conflict = %v", err)
			}
			fixture.requireNoRecord(t)
		})
	}
}

func TestTeamDeclareRefusesInvalidRosterProgramAndModel(t *testing.T) {
	for _, test := range []struct {
		name string
		args func(*teamDeclareFixture) []string
		want string
	}{
		{name: "handle outside roster", args: func(f *teamDeclareFixture) []string {
			return []string{"--lead", "stranger=opus", "--program", "stranger=claude", "--worktree", "stranger=" + f.repo, "alpha"}
		}, want: "roster"},
		{name: "unknown program", args: func(f *teamDeclareFixture) []string {
			return []string{"--lead", "other=opus", "--program", "other=shell", "--worktree", "other=" + f.repo, "alpha"}
		}, want: "unsupported seat program"},
		{name: "invalid model", args: func(f *teamDeclareFixture) []string {
			return []string{"--lead", "director=--unsafe", "alpha"}
		}, want: "invalid model"},
		{name: "duplicate handles", args: func(f *teamDeclareFixture) []string {
			return []string{"--lead", "other=opus", "--coder", "other=opus", "--program", "other=claude", "--worktree", "other=" + f.repo, "alpha"}
		}, want: "duplicate declared seat handle"},
		{name: "repo conflict", args: func(f *teamDeclareFixture) []string {
			return []string{"--lead", "director=opus", "--repo", filepath.Dir(f.repo), "alpha"}
		}, want: "main worktree"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTeamDeclareFixture(t)
			_, err := runDeclaredTeam(t, test.args(fixture))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("declaration error = %v, want %q", err, test.want)
			}
			fixture.requireNoRecord(t)
		})
	}
}

func TestTeamDeclareReadsJSONFile(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	path := filepath.Join(t.TempDir(), "team.json")
	data := []byte(`{"schema":1,"name":"alpha","session":"alpha","lead":{"handle":"director","model":"opus"},"coders":[{"handle":"writer","model":"gpt-astra"}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runDeclaredTeam(t, []string{"--file", path, "alpha"}); err != nil {
		t.Fatal(err)
	}
	record, err := team.ReadRecord(fixture.base, "alpha")
	if err != nil || record.Lead.Program != "claude" || record.Coders[0].Program != "codex" || record.Repo != fixture.repo {
		t.Fatalf("file declaration = %+v, error=%v", record, err)
	}
}

func TestTeamDeclareRejectsInvalidFileMetadata(t *testing.T) {
	for _, test := range []struct {
		name, data, want string
	}{
		{name: "caller timestamp", data: `{"created_utc":"2020-01-01T00:00:00Z"}`, want: "timestamps"},
		{name: "caller close timestamp", data: `{"closed_utc":"2020-01-01T00:00:00Z"}`, want: "timestamps"},
		{name: "caller subject digest", data: `{"subject_digest":"sha256:abc"}`, want: "declaration timestamps"},
		{name: "caller model history", data: `{"lead":{"handle":"director","model":"opus","models":[{"model":"opus","since":"2020-01-01T00:00:00Z"}]}}`, want: "declaration model history is owned by internal/team"},
		{name: "duplicate key", data: `{"lead":{"handle":"director","model":"opus","model":"sonnet"}}`, want: "duplicate key"},
		{name: "case variant duplicate key", data: `{"lead":{"handle":"director","model":"opus","Model":"sonnet"}}`, want: "duplicate key"},
		{name: "Unicode fold duplicate key", data: `{"lead":{"handle":"director","model":"opus"},"coders":[{"handle":"writer","model":"gpt-astra"}],"coderſ":[]}`, want: "duplicate key"},
		{name: "invalid UTF-8", data: "{\xff}", want: "UTF-8"},
		{name: "launched origin", data: `{"origin":"launched"}`, want: "origin"},
		{name: "unknown field", data: `{"unknown":true}`, want: "unknown field"},
		{name: "trailing JSON", data: `{} {}`, want: "trailing JSON"},
		{name: "session mismatch", data: `{"session":"beta"}`, want: "must both equal"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTeamDeclareFixture(t)
			path := filepath.Join(t.TempDir(), "team.json")
			if err := os.WriteFile(path, []byte(test.data), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := runDeclaredTeam(t, []string{"--file", path, "alpha"})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("file error = %v, want %q", err, test.want)
			}
			fixture.requireNoRecord(t)
		})
	}
}

func TestTeamDeclareRejectsFileCombinedWithSeatFlags(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	path := filepath.Join(t.TempDir(), "team.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := runDeclaredTeam(t, []string{"--file", path, "--lead", "director=opus", "alpha"})
	if err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("file and flag error = %v", err)
	}
	fixture.requireNoRecord(t)
}

func TestTeamDeclareRejectsUnknownAndDuplicateFactFlags(t *testing.T) {
	for _, test := range []struct {
		name string
		args func(*teamDeclareFixture) []string
		want string
	}{
		{name: "duplicate program", args: func(f *teamDeclareFixture) []string {
			return []string{"--lead", "other=opus", "--program", "other=claude", "--program", "other=claude", "--worktree", "other=" + f.repo, "alpha"}
		}, want: "duplicate program"},
		{name: "duplicate worktree", args: func(f *teamDeclareFixture) []string {
			return []string{"--lead", "other=opus", "--program", "other=claude", "--worktree", "other=" + f.repo, "--worktree", "other=" + f.repo, "alpha"}
		}, want: "duplicate worktree"},
		{name: "fact for unknown seat", args: func(f *teamDeclareFixture) []string {
			return []string{"--lead", "director=opus", "--program", "stranger=claude", "alpha"}
		}, want: "undeclared handle stranger"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTeamDeclareFixture(t)
			_, err := runDeclaredTeam(t, test.args(fixture))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("fact flag error = %v, want %q", err, test.want)
			}
			fixture.requireNoRecord(t)
		})
	}
}

func TestTeamDeclareReplayAndModelChangePreserveHistory(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	const declaredAt = "2020-01-01T00:00:00Z"
	existing, err := team.NewRecord(team.Record{
		Schema: team.SchemaVersion, Name: "alpha", Session: "alpha", Repo: fixture.repo, State: "open", Origin: team.OriginDeclared,
		CreatedUTC: declaredAt,
		Lead:       team.Seat{Handle: "director", Program: "claude", Model: "opus", Worktree: fixture.repo},
		Coders:     []team.Seat{{Handle: "writer", Program: "codex", Model: "gpt-astra", Worktree: fixture.repo}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := team.EnsureRecord(fixture.base, existing); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(fixture.recordPath())
	if err != nil {
		t.Fatal(err)
	}
	out, err := runDeclaredTeam(t, append([]string{"--json"}, fixture.args()...))
	if err != nil {
		t.Fatalf("identical replay = %v", err)
	}
	var stored, replay map[string]any
	if err := json.Unmarshal(before, &stored); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(out), &replay); err != nil || replay["created_utc"] != stored["created_utc"] {
		t.Fatalf("replay changed the reported declaration time: stored=%s replay=%s, error=%v", before, out, err)
	}
	after, err := os.ReadFile(fixture.recordPath())
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("identical replay changed bytes: %v", err)
	}
	fixture.publish(t, "director", "claude", "lead", "sonnet", fixture.repo)
	changeBefore := time.Now().UTC().Add(-time.Second)
	if _, err := runDeclaredTeam(t, []string{"--lead", "director=sonnet", "--coder", "writer=gpt-astra", "alpha"}); err != nil {
		t.Fatal(err)
	}
	record, err := team.ReadRecord(fixture.base, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if record.Lead.Model != "sonnet" || len(record.Lead.Models) != 2 || record.Lead.Models[0].Since != record.CreatedUTC {
		t.Fatalf("changed model history = %+v", record.Lead.Models)
	}
	changedAt, err := time.Parse(time.RFC3339, record.Lead.Models[1].Since)
	if err != nil || changedAt.Before(changeBefore) || len(record.Coders[0].Models) != 1 {
		t.Fatalf("model change was backdated or changed a sibling: lead=%+v coder=%+v", record.Lead.Models, record.Coders[0].Models)
	}
}

func TestTeamDeclareRefusesExistingLaunchedAndDifferentRecords(t *testing.T) {
	t.Run("launched", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		launched := team.Record{
			Schema: team.SchemaVersion, Name: "alpha", Session: "alpha", Repo: fixture.repo, State: "open", Origin: team.OriginLaunched,
			SubjectDigest: "sha256:" + strings.Repeat("a", 64), CreatedUTC: "2026-12-09T20:00:00Z",
			Lead: team.Seat{Handle: "alpha-lead", Program: "claude", Model: "opus", Worktree: fixture.repo}, Coders: []team.Seat{},
		}
		if err := team.EnsureRecord(fixture.base, launched); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(fixture.recordPath())
		if err != nil {
			t.Fatal(err)
		}
		_, err = runDeclaredTeam(t, fixture.args())
		if GetExitCode(err) != ExitActionRequired {
			t.Fatalf("launched declaration error = %v, code=%d", err, GetExitCode(err))
		}
		after, err := os.ReadFile(fixture.recordPath())
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("launched record changed: %v", err)
		}
	})
	t.Run("closed declared", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		if _, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "alpha"}); err != nil {
			t.Fatal(err)
		}
		if _, err := team.CloseDeclaredRecord(fixture.base, "alpha"); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(fixture.recordPath())
		if err != nil {
			t.Fatal(err)
		}
		_, err = runDeclaredTeam(t, []string{"--lead", "other=opus", "alpha"})
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "cannot be declared again") {
			t.Fatalf("closed declaration error = %v, code=%d", err, GetExitCode(err))
		}
		after, err := os.ReadFile(fixture.recordPath())
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("closed declaration changed bytes: %v", err)
		}
	})
	t.Run("different declared seats", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		if _, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "alpha"}); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(fixture.recordPath())
		if err != nil {
			t.Fatal(err)
		}
		_, err = runDeclaredTeam(t, []string{"--lead", "other=opus", "--program", "other=claude", "--worktree", "other=" + fixture.repo, "alpha"})
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "close this team record and declare a new session") {
			t.Fatalf("different declaration error = %v, code=%d", err, GetExitCode(err))
		}
		after, err := os.ReadFile(fixture.recordPath())
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("different declaration changed bytes: %v", err)
		}
	})
}

func TestTeamDeclareRefusesLiveBindingAndAgentOwnerOverride(t *testing.T) {
	t.Run("unreadable binding", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		if err := os.MkdirAll(filepath.Join(fixture.root, "meta", "launch"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fixture.root, "meta", "launch", "binding.json"), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := runDeclaredTeam(t, fixture.args())
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "declare the fleet in a new session") || strings.Contains(err.Error(), "amq launch close") {
			t.Fatalf("unreadable binding error = %v, code=%d", err, GetExitCode(err))
		}
		fixture.requireNoRecord(t)
	})
	for _, test := range []struct {
		name  string
		actor string
	}{
		{name: "agent owner override", actor: reservedHumanHandle},
		{name: "empty agent owner override", actor: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTeamDeclareFixture(t)
			t.Setenv(envMe, "worker")
			_, err := runDeclaredTeam(t, append([]string{"--me", test.actor}, fixture.args()...))
			if GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "amq team declare") {
				t.Fatalf("owner override error = %v, code=%d", err, GetExitCode(err))
			}
			fixture.requireNoRecord(t)
		})
	}
}

func teamDeclarePlainTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(testRealTempDir, "team-declare-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if top, err := workspace.TopLevel(dir); err == nil {
		t.Fatalf("declaration temp directory is inside Git worktree %q", top)
	}
	return dir
}

func TestTeamDeclareRepoFallbackRequiresExplicitRepo(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	plain := teamDeclarePlainTempDir(t)
	fixture.publish(t, "director", "claude", "lead", "opus", plain)
	_, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "alpha"})
	if err == nil || !strings.Contains(err.Error(), "use --repo") {
		t.Fatalf("missing repo error = %v", err)
	}
	if _, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "--repo", plain, "alpha"}); err != nil {
		t.Fatalf("explicit repo fallback = %v", err)
	}
	wantRepo, err := filepath.EvalSymlinks(plain)
	if err != nil {
		t.Fatal(err)
	}
	record, err := team.ReadRecord(fixture.base, "alpha")
	if err != nil || record.Repo != wantRepo {
		t.Fatalf("explicit repo = %+v, error=%v", record, err)
	}
}

func TestTeamDeclareReadsBaseRosterIdentityFromBaseRoot(t *testing.T) {
	t.Run("valid base seat", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		publishDeclaredIdentity(t, fixture.base, "hub", "claude", "coder", "opus", fixture.repo)
		if _, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "--coder", "hub=opus", "alpha"}); err != nil {
			t.Fatal(err)
		}
		record, err := team.ReadRecord(fixture.base, "alpha")
		if err != nil || len(record.Coders) != 1 || record.Coders[0].Program != "claude" || record.Coders[0].Worktree != fixture.repo {
			t.Fatalf("base identity declaration = %+v, error=%v", record, err)
		}
	})
	t.Run("conflicting base seat", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		publishDeclaredIdentity(t, fixture.base, "hub", "claude", "coordinator", "sonnet", fixture.repo)
		_, err := runDeclaredTeam(t, []string{
			"--lead", "director=opus", "--coder", "hub=gpt-5.5",
			"--program", "hub=codex", "--worktree", "hub=" + fixture.repo, "alpha",
		})
		if err == nil || !strings.Contains(err.Error(), "program") || !strings.Contains(err.Error(), "hub") {
			t.Fatalf("base identity conflict = %v", err)
		}
		fixture.requireNoRecord(t)
	})
}

func TestTeamDeclareUsesMainRepositoryForLinkedWorktree(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	commit := exec.Command("git", "-C", fixture.repo,
		"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
		"commit", "--allow-empty", "-m", "fixture")
	if output, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, output)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	if output, err := exec.Command("git", "-C", fixture.repo, "worktree", "add", "--detach", linked, "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v: %s", err, output)
	}
	linked, err := filepath.EvalSymlinks(linked)
	if err != nil {
		t.Fatal(err)
	}
	fixture.publish(t, "director", "claude", "lead", "opus", linked)
	if _, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "--repo", fixture.repo, "alpha"}); err != nil {
		t.Fatal(err)
	}
	record, err := team.ReadRecord(fixture.base, "alpha")
	if err != nil || record.Repo != fixture.repo || record.Lead.Worktree != linked {
		t.Fatalf("linked worktree declaration = %+v, error=%v", record, err)
	}
}

func TestDeclaredMainWorktreeResolvesReportedSymlink(t *testing.T) {
	root := teamDeclarePlainTempDir(t)
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$*" in
  *"config --includes"*) exit 0 ;;
  *"rev-parse --show-toplevel"*) printf '%s\n' "$TEST_MAIN_ROOT" ;;
  *"worktree list --porcelain -z"*) printf 'worktree %s\000' "$TEST_ALIAS_ROOT" ;;
  *) printf 'unexpected git args: %s\n' "$*" >&2; exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_MAIN_ROOT", real)
	t.Setenv("TEST_ALIAS_ROOT", alias)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	got, err := declaredMainWorktree(real)
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(real)
	if err != nil || got != want {
		t.Fatalf("main worktree = %q, want resolved %q, error=%v", got, want, err)
	}
}

func TestTeamDeclareResolvesSymlinkedWorktree(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(fixture.repo, alias); err != nil {
		t.Fatal(err)
	}
	fixture.publish(t, "director", "claude", "lead", "opus", alias)
	if _, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "alpha"}); err != nil {
		t.Fatal(err)
	}
	record, err := team.ReadRecord(fixture.base, "alpha")
	if err != nil || record.Lead.Worktree != fixture.repo {
		t.Fatalf("symlinked worktree = %+v, error=%v", record.Lead, err)
	}
	fixture.publish(t, "director", "claude", "lead", "opus", fixture.repo)
	if _, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "--worktree", "director=" + alias, "alpha"}); err != nil {
		t.Fatalf("equivalent symlink and resolved worktrees conflicted: %v", err)
	}
}

func TestTeamDeclareAcceptsTrailingSlashWorktree(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	path := fixture.repo + string(filepath.Separator)
	if _, err := runDeclaredTeam(t, []string{"--lead", "other=opus", "--program", "other=claude", "--worktree", "other=" + path, "alpha"}); err != nil {
		t.Fatal(err)
	}
	record, err := team.ReadRecord(fixture.base, "alpha")
	if err != nil || record.Lead.Worktree != fixture.repo {
		t.Fatalf("trailing-slash worktree = %+v, error=%v", record.Lead, err)
	}
}

func TestTeamDeclareRefusesUnsafeOrSharedWorktrees(t *testing.T) {
	t.Run("relative path", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		_, err := runDeclaredTeam(t, []string{"--lead", "other=opus", "--program", "other=claude", "--worktree", "other=rel/x", "alpha"})
		if err == nil || !strings.Contains(err.Error(), "worktree for handle other must be an absolute path") {
			t.Fatalf("relative worktree error = %v", err)
		}
		fixture.requireNoRecord(t)
	})
	t.Run("regular file", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		path := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(path, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		fixture.publish(t, "director", "claude", "lead", "opus", path)
		_, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "alpha"})
		if err == nil || !strings.Contains(err.Error(), "not a directory") {
			t.Fatalf("file worktree error = %v", err)
		}
		fixture.requireNoRecord(t)
	})
	for _, test := range []struct {
		name string
		path func(*testing.T) string
	}{
		{name: "filesystem root", path: func(*testing.T) string { return string(filepath.Separator) }},
		{name: "home folder", path: func(t *testing.T) string {
			home, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			return home
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTeamDeclareFixture(t)
			fixture.publish(t, "director", "claude", "lead", "opus", test.path(t))
			_, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "alpha"})
			if err == nil || !strings.Contains(err.Error(), "must not be the filesystem root or home folder") {
				t.Fatalf("unsafe worktree error = %v", err)
			}
			fixture.requireNoRecord(t)
		})
	}
	t.Run("two coders share", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		_, err := runDeclaredTeam(t, []string{
			"--lead", "director=opus", "--coder", "writer=gpt-astra", "--coder", "other=gpt-astra",
			"--program", "other=codex", "--worktree", "other=" + fixture.repo, "alpha",
		})
		if err == nil || !strings.Contains(err.Error(), "coders must have distinct worktrees") {
			t.Fatalf("shared coder worktree error = %v", err)
		}
		fixture.requireNoRecord(t)
	})
}

func TestTeamDeclareNamesReservedHumanSeatHandle(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	_, err := runDeclaredTeam(t, []string{
		"--lead", reservedHumanHandle + "=opus", "--program", reservedHumanHandle + "=claude",
		"--worktree", reservedHumanHandle + "=" + fixture.repo, "alpha",
	})
	if err == nil || !strings.Contains(err.Error(), "handle "+reservedHumanHandle) || strings.Contains(err.Error(), "invalid seat 0") {
		t.Fatalf("reserved handle error = %v", err)
	}
	fixture.requireNoRecord(t)
}
