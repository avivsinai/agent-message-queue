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
	if err := fsq.EnsureAgentDirs(f.root, handle); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(f.root, identity)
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
		if err == nil || !strings.Contains(err.Error(), "worktree") {
			t.Fatalf("worktree conflict error = %v", err)
		}
		fixture.requireNoRecord(t)
	})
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
		}, want: "conflicts with the lead worktree"},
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

func TestTeamDeclareReplayAndModelChangePreserveHistory(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	if _, err := runDeclaredTeam(t, fixture.args()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(fixture.recordPath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runDeclaredTeam(t, fixture.args()); err != nil {
		t.Fatalf("identical replay = %v", err)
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
		if GetExitCode(err) != ExitActionRequired {
			t.Fatalf("different declaration error = %v, code=%d", err, GetExitCode(err))
		}
		after, err := os.ReadFile(fixture.recordPath())
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("different declaration changed bytes: %v", err)
		}
	})
}

func TestTeamDeclareRefusesLiveBindingAndAgentOwnerOverride(t *testing.T) {
	t.Run("live binding", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		if err := os.MkdirAll(filepath.Join(fixture.root, "meta", "launch"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fixture.root, "meta", "launch", "binding.json"), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := runDeclaredTeam(t, fixture.args())
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "live launch binding") {
			t.Fatalf("live binding error = %v, code=%d", err, GetExitCode(err))
		}
		fixture.requireNoRecord(t)
	})
	t.Run("agent owner override", func(t *testing.T) {
		fixture := newTeamDeclareFixture(t)
		t.Setenv(envMe, "worker")
		_, err := runDeclaredTeam(t, append([]string{"--me", reservedHumanHandle}, fixture.args()...))
		if GetExitCode(err) != ExitContextMismatch {
			t.Fatalf("owner override error = %v, code=%d", err, GetExitCode(err))
		}
		fixture.requireNoRecord(t)
	})
}

func TestTeamDeclareRepoFallbackRequiresExplicitRepo(t *testing.T) {
	fixture := newTeamDeclareFixture(t)
	plain := t.TempDir()
	fixture.publish(t, "director", "claude", "lead", "opus", plain)
	_, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "alpha"})
	if err == nil || !strings.Contains(err.Error(), "use --repo") {
		t.Fatalf("missing repo error = %v", err)
	}
	if _, err := runDeclaredTeam(t, []string{"--lead", "director=opus", "--repo", plain, "alpha"}); err != nil {
		t.Fatalf("explicit repo fallback = %v", err)
	}
	record, err := team.ReadRecord(fixture.base, "alpha")
	if err != nil || record.Repo != plain {
		t.Fatalf("explicit repo = %+v, error=%v", record, err)
	}
}
