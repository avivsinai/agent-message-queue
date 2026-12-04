package launch

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestProjectConfigRoundTripAndStrictAuthority(t *testing.T) {
	cfg := ProjectConfig{
		Schema: ProjectConfigSchema, DefaultSession: "collab",
		Agents: []ProjectAgentConfig{
			{Handle: "claude", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
			{Handle: "codex", Adapter: "codex", Command: []string{"codex"}, ResumePolicy: ResumeDisabled},
		},
		Layout: LayoutIntent{Type: LayoutColumns},
	}
	data, err := MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatalf("MarshalProjectConfig: %v", err)
	}
	parsed, err := ParseProjectConfig(".amq/launch.json", data)
	if err != nil {
		t.Fatalf("ParseProjectConfig: %v", err)
	}
	if parsed.DefaultSession != "collab" || len(parsed.Agents) != 2 {
		t.Fatalf("parsed config = %#v", parsed)
	}
	for _, hostile := range []string{
		`{"schema":1,"default_session":"collab","agents":[{"handle":"claude","adapter":"claude","command":["bash","./agent"],"resume_policy":"resume"}],"layout":{"type":"columns"}}`,
		`{"schema":1,"default_session":"collab","agents":[{"handle":"cursor","adapter":"cursor-agent","command":["/tmp/agent"],"resume_policy":"resume"}],"layout":{"type":"columns"}}`,
		`{"schema":1,"default_session":"collab","agents":[{"handle":"claude","adapter":"claude","command":["claude"],"resume_policy":"resume"}],"layout":{"type":"columns"},"root":"elsewhere"}`,
		`{"schema":1,"default_session":"../escape","agents":[{"handle":"claude","adapter":"claude","command":["claude"],"resume_policy":"resume"}],"layout":{"type":"columns"}}`,
	} {
		if _, err := ParseProjectConfig(".amq/launch.json", []byte(hostile)); err == nil {
			t.Fatalf("hostile config accepted: %s", hostile)
		}
	}
}

func TestProjectConfigNormalizesLegacyMinimalRoster(t *testing.T) {
	parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"agents":[{"handle":"claude","command":["claude"]}]}`))
	if err != nil {
		t.Fatalf("ParseProjectConfig: %v", err)
	}
	if parsed.DefaultSession != DefaultSessionName || parsed.Layout.Type != LayoutColumns {
		t.Fatalf("normalized project defaults = %#v", parsed)
	}
	agent := parsed.Agents[0]
	if agent.Adapter != "claude" || agent.ResumePolicy != ResumeEnabled {
		t.Fatalf("normalized agent defaults = %#v", agent)
	}
}

func TestProjectConfigResolvesPerAgentNamedPrecedence(t *testing.T) {
	boolPointer := func(value bool) *bool { return &value }
	for _, test := range []struct {
		name    string
		project *bool
		agent   *bool
		want    bool
	}{
		{name: "default enabled", want: true},
		{name: "project false", project: boolPointer(false), want: false},
		{name: "agent true overrides project false", project: boolPointer(false), agent: boolPointer(true), want: true},
		{name: "agent false overrides project true", project: boolPointer(true), agent: boolPointer(false), want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := ProjectConfig{Named: test.project}
			agent := ProjectAgentConfig{Named: test.agent}
			if got := cfg.EffectiveAgentNamed(agent); got != test.want {
				t.Fatalf("effective named = %v, want %v", got, test.want)
			}
		})
	}

	parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"named":false,"agents":[{"handle":"claude","command":["claude"],"named":true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Agents[0].Named == nil || !*parsed.Agents[0].Named || !parsed.EffectiveAgentNamed(parsed.Agents[0]) {
		t.Fatalf("per-agent named override = %#v", parsed.Agents[0].Named)
	}
	data, err := MarshalProjectConfig(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"named": true`) {
		t.Fatalf("marshaled config omitted per-agent named override: %s", data)
	}
}

// roleTestProject points the user's AMQ home at a fresh home and returns the
// declaration path of a fresh project with its project and user role
// directories.
func roleTestProject(t *testing.T) (declaration, projectRoles, userRoles string) {
	t.Helper()
	project, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return filepath.Join(project, ".amq", "launch.json"), filepath.Join(project, ".amq", "roles"), filepath.Join(home, ".amq", "roles")
}

func writeRole(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestProjectConfigSeatRoleResolvesToTheSeatWrittenInFull(t *testing.T) {
	declaration, projectRoles, userRoles := roleTestProject(t)
	writeRole(t, projectRoles, "reviewer", `{"schema":1,"command":["codex","--model","gpt-5.6"],"env":{"REVIEW":"1"},"resume_policy":"fresh"}`)
	writeRole(t, userRoles, "reviewer", `{"schema":1,"command":["claude"]}`)
	writeRole(t, userRoles, "builder", `{"schema":1,"command":["claude","--effort","high"]}`)

	withRoles, err := ParseProjectConfig(declaration, []byte(`{"schema":1,"agents":[
		{"handle":"reviewer","role":"reviewer","cwd":"review"},
		{"handle":"builder","role":"builder","named":false}]}`))
	if err != nil {
		t.Fatalf("ParseProjectConfig with roles: %v", err)
	}
	inFull, err := ParseProjectConfig(declaration, []byte(`{"schema":1,"agents":[
		{"handle":"reviewer","command":["codex","--model","gpt-5.6"],"env":{"REVIEW":"1"},"resume_policy":"fresh","cwd":"review"},
		{"handle":"builder","command":["claude","--effort","high"],"named":false}]}`))
	if err != nil {
		t.Fatalf("ParseProjectConfig in full: %v", err)
	}
	wantFiles := []string{filepath.Join(projectRoles, "reviewer.json"), filepath.Join(userRoles, "builder.json")}
	resolved := withRoles
	resolved.Agents = append([]ProjectAgentConfig(nil), withRoles.Agents...)
	for i := range resolved.Agents {
		if resolved.Agents[i].Role != resolved.Agents[i].Handle || resolved.Agents[i].RoleFile != wantFiles[i] {
			t.Fatalf("agent %d role = %q from %q, want %q from %q", i, resolved.Agents[i].Role, resolved.Agents[i].RoleFile, resolved.Agents[i].Handle, wantFiles[i])
		}
		resolved.Agents[i].Role, resolved.Agents[i].RoleFile, resolved.Agents[i].RoleFileResolved = "", "", ""
	}
	if !reflect.DeepEqual(resolved, inFull) {
		t.Fatalf("resolved seats = %#v\nwant %#v", resolved.Agents, inFull.Agents)
	}

	// Written back, as setup does, a role seat keeps only its seat fields.
	data, err := MarshalProjectConfig(withRoles)
	if err != nil {
		t.Fatal(err)
	}
	reparsed, err := ParseProjectConfig(declaration, data)
	if err != nil {
		t.Fatalf("reparse written declaration: %v\n%s", err, data)
	}
	if !reflect.DeepEqual(reparsed, withRoles) {
		t.Fatalf("written declaration %s reparsed to %#v", data, reparsed.Agents)
	}
}

func TestProjectConfigSeatRoleRefusals(t *testing.T) {
	for _, test := range []struct {
		name string
		role string
		// link makes the project role a link with no target beside a valid
		// user role of the same name.
		link bool
		seat string
		want func(projectRoles, userRoles string) []string
	}{
		{
			name: "role not found",
			seat: `{"handle":"reviewer","role":"ghost"}`,
			want: func(projectRoles, userRoles string) []string {
				return []string{`role "ghost" not found`, filepath.Join(projectRoles, "ghost.json"), filepath.Join(userRoles, "ghost.json")}
			},
		},
		{
			name: "name fails the handle rule",
			seat: `{"handle":"reviewer","role":"-reviewer"}`,
			want: func(string, string) []string { return []string{`invalid role "-reviewer"`} },
		},
		{
			name: "unknown field",
			role: `{"schema":1,"command":["claude"],"handle":"reviewer"}`,
			seat: `{"handle":"reviewer","role":"reviewer"}`,
			want: func(projectRoles, _ string) []string {
				return []string{filepath.Join(projectRoles, "reviewer.json"), `unknown field "handle"`}
			},
		},
		{
			name: "role names a role",
			role: `{"schema":1,"command":["claude"],"role":"builder"}`,
			seat: `{"handle":"reviewer","role":"reviewer"}`,
			want: func(projectRoles, _ string) []string {
				return []string{filepath.Join(projectRoles, "reviewer.json"), `unknown field "role"`}
			},
		},
		{
			name: "schema is not 1",
			role: `{"schema":2,"command":["claude"]}`,
			seat: `{"handle":"reviewer","role":"reviewer"}`,
			want: func(projectRoles, _ string) []string {
				return []string{filepath.Join(projectRoles, "reviewer.json"), "unsupported role schema 2"}
			},
		},
		{
			// PR #1813 review: a project role link with no target fell through
			// to the user role of the same name.
			name: "role link has no target",
			link: true,
			seat: `{"handle":"reviewer","role":"reviewer"}`,
			want: func(projectRoles, _ string) []string {
				return []string{"role file " + filepath.Join(projectRoles, "reviewer.json") + ": symbolic link has no target"}
			},
		},
		{
			// PR #1813 review: a role that fails the seat validator did not
			// name the role file.
			name: "role fails the seat validator",
			role: `{"schema":1,"resume_policy":"fresh"}`,
			seat: `{"handle":"reviewer","role":"reviewer"}`,
			want: func(projectRoles, _ string) []string {
				return []string{"role file " + filepath.Join(projectRoles, "reviewer.json") + `: agent "reviewer" has no adapter`}
			},
		},
		{
			name: "seat also sets a role field",
			role: `{"schema":1,"command":["claude"]}`,
			seat: `{"handle":"reviewer","role":"reviewer","env":{"REVIEW":"1"}}`,
			want: func(string, string) []string {
				return []string{`agent "reviewer" names role "reviewer" and also sets "env"`}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			declaration, projectRoles, userRoles := roleTestProject(t)
			if test.role != "" {
				writeRole(t, projectRoles, "reviewer", test.role)
			}
			if test.link {
				writeRole(t, userRoles, "reviewer", `{"schema":1,"command":["claude"]}`)
				if err := os.MkdirAll(projectRoles, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(projectRoles, "missing.json"), filepath.Join(projectRoles, "reviewer.json")); err != nil {
					t.Fatal(err)
				}
			}
			_, err := ParseProjectConfig(declaration, []byte(`{"schema":1,"agents":[`+test.seat+`]}`))
			if err == nil {
				t.Fatal("declaration accepted")
			}
			for _, want := range test.want(projectRoles, userRoles) {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error = %v, want it to name %s", err, want)
				}
			}
		})
	}
}

func TestLocalConfigRejectsAuthorityFields(t *testing.T) {
	for _, field := range []string{"agents", "default_session", "argv", "env", "cwd", "bypass_args", "root", "named"} {
		raw := `{"schema":1,"launcher_preference":["commands"],"` + field + `":"forged"}`
		_, err := ParseLocalConfig(".amq/launch.local.json", []byte(raw))
		var conflict *ConfigAuthorityConflictError
		if !errors.As(err, &conflict) || conflict.Field != field {
			t.Fatalf("field %s error = %T %v", field, err, err)
		}
	}
	if _, err := ParseLocalConfig("local", []byte(`{"schema":1,"launcher_preference":["commands"],"unknown":true}`)); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("unknown local field error = %v", err)
	}
}

func TestLocalConfigRequiresCommandsFallback(t *testing.T) {
	_, err := MarshalLocalConfig(LocalConfig{Schema: LocalConfigSchema, LauncherPreference: []string{LauncherTMux}})
	if err == nil || !strings.Contains(err.Error(), LauncherCommands) {
		t.Fatalf("error = %v", err)
	}
}
