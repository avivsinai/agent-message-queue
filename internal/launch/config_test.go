package launch

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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

// Review finding: saved team declarations had no seat roles for launch identity facts.
func TestProjectConfigDeclaredLaunchRoleRoundTrip(t *testing.T) {
	raw := []byte(`{"schema":1,"default_session":"alpha","agents":[{"handle":"alpha-lead","launch_role":"lead","command":["pi"]},{"handle":"alpha-1","launch_role":"coder","command":["pi"]}]}`)
	parsed, err := ParseProjectConfig(".amq/launch.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"lead", "coder"} {
		if parsed.Agents[i].LaunchRole != want {
			t.Errorf("agent %d launch role = %q, want %q", i, parsed.Agents[i].LaunchRole, want)
		}
		if facts := launchFactsForDeclaration(parsed.Agents[i]); facts == nil || facts.Role != want {
			t.Errorf("agent %d launch facts = %+v, want role %q", i, facts, want)
		}
	}
	encoded, err := MarshalProjectConfig(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"launch_role": "lead"`) {
		t.Fatalf("declaration omitted launch role:\n%s", encoded)
	}
	reparsed, err := ParseProjectConfig(".amq/launch.json", encoded)
	if err != nil || !reflect.DeepEqual(reparsed, parsed) {
		t.Fatalf("launch role round trip changed config:\ngot %#v\nwant %#v\nerr %v", reparsed, parsed, err)
	}
	invalid := strings.Replace(string(raw), `"launch_role":"lead"`, `"launch_role":"Lead"`, 1)
	if _, err := ParseProjectConfig(".amq/launch.json", []byte(invalid)); err == nil || !strings.Contains(err.Error(), "invalid launch role") {
		t.Fatalf("invalid launch role error = %v", err)
	}
}

func TestProjectConfigRejectsDuplicateJSONKeys(t *testing.T) {
	for _, test := range []struct{ name, document, path string }{
		{name: "top level", document: `{"schema":1,"agents":[],"agents":[{"handle":"claude","command":["claude"]}]}`, path: "$.agents"},
		{name: "inside seat", document: `{"schema":1,"agents":[{"handle":"claude","command":["claude"],"model":"one","model":"two"}]}`, path: "$.agents[0].model"},
		{name: "case variant", document: `{"schema":1,"agents":[{"handle":"claude","command":["claude"],"model":"one","Model":"two"}]}`, path: "$.agents[0].Model"},
		{name: "nested map", document: `{"schema":1,"agents":[{"handle":"claude","command":["claude"],"env":{"MODEL":"one","model":"two"}}]}`, path: "$.agents[0].env.model"},
		{name: "unicode fold", document: `{"schema":1,"ſchema":2,"agents":[{"handle":"claude","command":["claude"]}]}`, path: "$.ſchema"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseProjectConfig(".amq/launch.json", []byte(test.document))
			if err == nil || !strings.Contains(err.Error(), "duplicate key "+strconv.Quote(test.path)) {
				t.Fatalf("duplicate config error = %v; want path %q", err, test.path)
			}
		})
	}

	data := []byte(`{"schema":1,"agents":[{"handle":"claude","command":["claude"],"env":{"MODEL":"one","OTHER":"two"}}]}`)
	first, err := ParseProjectConfig(".amq/launch.json", data)
	if err != nil {
		t.Fatalf("valid config: %v", err)
	}
	second, err := ParseProjectConfig(".amq/launch.json", data)
	if err != nil {
		t.Fatalf("valid config replay: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("valid config changed on replay:\nfirst = %#v\nsecond = %#v", first, second)
	}
	firstDigest, err := projectConfigDigest(first)
	if err != nil {
		t.Fatal(err)
	}
	secondDigest, err := projectConfigDigest(second)
	if err != nil {
		t.Fatal(err)
	}
	if firstDigest != secondDigest {
		t.Fatalf("valid config digest changed: %q != %q", firstDigest, secondDigest)
	}
}

func TestProjectConfigNativeAdoptionGrammarAndUniqueness(t *testing.T) {
	const nativeID = "11111111-1111-4111-8111-111111111111"
	parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"agents":[{"handle":"claude","command":["claude"],"adopt_conversation":"`+nativeID+`"}]}`))
	if err != nil || parsed.Agents[0].AdoptConversation != nativeID {
		t.Fatalf("native adoption config = %#v, %v", parsed, err)
	}
	for name, document := range map[string]string{
		"noncanonical": `{"schema":1,"agents":[{"handle":"claude","command":["claude"],"adopt_conversation":"11111111-1111-4111-8111-11111111111"}]}`,
		"duplicate":    `{"schema":1,"agents":[{"handle":"one","command":["claude"],"adopt_conversation":"` + nativeID + `"},{"handle":"two","command":["claude"],"adopt_conversation":"` + nativeID + `"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseProjectConfig(".amq/launch.json", []byte(document)); err == nil {
				t.Fatal("invalid native adoption declaration was accepted")
			}
		})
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

// Omitting resume input preserves the roster digest assigned to existing configurations.
func TestProjectConfigWithoutResumeInputKeepsRosterDigest(t *testing.T) {
	cfg := ProjectConfig{
		Schema: ProjectConfigSchema, DefaultSession: DefaultSessionName,
		Agents: []ProjectAgentConfig{{Handle: "claude", Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeEnabled}},
		Layout: LayoutIntent{Type: LayoutColumns},
	}
	digest, err := projectConfigDigest(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Review found that adding a mailbox invalidated the recovery journal.
	cfg.External = []string{"observer"}
	if changed, err := projectConfigDigest(cfg); err != nil || changed != digest {
		t.Fatalf("external mailbox changed roster digest: %s, %v", changed, err)
	}
	const beforeResumeInput = "dd418c193ad5872a12151c5d3c24b7da3fd2c9ba39f7db8d71fa899453828a59"
	if digest != beforeResumeInput {
		t.Fatalf("roster digest = %s, want pre-resume-input digest %s", digest, beforeResumeInput)
	}
	// #2699's crash-journal ruling (https://github.com/avivsinai/agent-message-queue/pull/2699#issuecomment-7821311446):
	// a released explicit-true declaration keeps its roster digest and resumes its journal.
	cfg.RecoverExitedSeats = true
	const releasedRecovery = "840b95ab49b15d979709064c7437e98c1e336366e934d2611727d3ae36aedc73"
	if got, err := projectConfigDigest(cfg); err != nil || got != releasedRecovery {
		t.Fatalf("explicit recovery roster digest = %s, %v; want released %s", got, err, releasedRecovery)
	}
}

// Reject resume input on policies and providers that cannot use it.
func TestProjectConfigRejectsUnsupportedResumeInput(t *testing.T) {
	input := &InitialInputRequest{Kind: InitialInputArgument, Value: "continue", SHA256: initialInputDigest("continue")}
	for _, test := range []struct {
		name   string
		agent  ProjectAgentConfig
		reason string
	}{
		{
			name: "fresh wrapper is structurally impossible",
			agent: ProjectAgentConfig{Handle: "seat", Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeFresh,
				ResumeInput: input, Wrapper: &Wrapper{Executable: "/usr/bin/true"}},
			reason: `resume input requires resume_policy "resume"`,
		},
		{
			name:   "disabled policy",
			agent:  ProjectAgentConfig{Handle: "seat", Adapter: CodexProvider, Command: []string{CodexProvider}, ResumePolicy: ResumeDisabled, ResumeInput: input},
			reason: `resume input requires resume_policy "resume"`,
		},
		{
			name:   "provider has no resume input carrier",
			agent:  ProjectAgentConfig{Handle: "seat", Adapter: GrokProvider, Command: []string{GrokProvider}, ResumePolicy: ResumeEnabled, ResumeInput: input},
			reason: "does not support resume input",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := test.agent.validateExecution(); err == nil || !strings.Contains(err.Error(), test.reason) {
				t.Fatalf("validation error = %v, want %q", err, test.reason)
			}
		})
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
	writeRole(t, projectRoles, "reviewer", `{"schema":1,"command":["codex","--model","gpt-5.6"],"env":{"REVIEW":"1"},"resume_policy":"resume","resume_input":{"kind":"argument","value":"continue review","sha256":"sha256:3097500da4ea6b75f03bcb8e74abdc0851fc88083428b8f95421532ff56ee7d8"}}`)
	writeRole(t, userRoles, "reviewer", `{"schema":1,"command":["claude"]}`)
	writeRole(t, userRoles, "builder", `{"schema":1,"command":["claude","--effort","high"]}`)

	withRoles, err := ParseProjectConfig(declaration, []byte(`{"schema":1,"agents":[
		{"handle":"reviewer","role":"reviewer","cwd":"review"},
		{"handle":"builder","role":"builder","named":false}]}`))
	if err != nil {
		t.Fatalf("ParseProjectConfig with roles: %v", err)
	}
	inFull, err := ParseProjectConfig(declaration, []byte(`{"schema":1,"agents":[
		{"handle":"reviewer","command":["codex","--model","gpt-5.6"],"env":{"REVIEW":"1"},"resume_policy":"resume","resume_input":{"kind":"argument","value":"continue review","sha256":"sha256:3097500da4ea6b75f03bcb8e74abdc0851fc88083428b8f95421532ff56ee7d8"},"cwd":"review"},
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
				return []string{`agent "reviewer" names role "reviewer" and also sets "env"`, "launch_role"}
			},
		},
		{
			// Review finding: different launch_role and role file names silently preferred launch_role.
			name: "launch role conflicts with role file",
			role: `{"schema":1,"command":["claude"]}`,
			seat: `{"handle":"reviewer","role":"reviewer","launch_role":"builder"}`,
			want: func(string, string) []string {
				return []string{`launch_role "builder" conflicts with role "reviewer"`}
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

// Issue #3115: Cursor mismatch advice names usable aliases, not Pi aliases.
func TestCursorExecutionMismatchNamesAcceptedAdapters(t *testing.T) {
	for _, tc := range []struct {
		name          string
		adapter       string
		command       string
		want          string
		wantNoAliases bool
	}{
		{name: "cursor harness in a fleet", adapter: "cursor", command: "cursor-agent", want: "accepted adapter names: cursor-agent, agent", wantNoAliases: true},
		{name: "Cursor provider with desktop command", adapter: CursorProvider, command: "cursor", want: "accepted adapter names: cursor-agent, agent", wantNoAliases: true},
		{name: "pi renamed executable", adapter: PiProvider, command: "pi-review", want: "user alias file"},
		{name: "other provider", adapter: ClaudeProvider, command: "other", want: "adapter-known", wantNoAliases: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := ProjectAgentConfig{Handle: "review", Adapter: tc.adapter, Command: []string{tc.command}, ResumePolicy: ResumeEnabled}
			err := agent.validateExecution()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if tc.wantNoAliases && strings.Contains(err.Error(), "user alias file") {
				t.Fatalf("inapplicable alias advice: %v", err)
			}
		})
	}
}
