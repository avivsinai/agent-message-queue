//go:build darwin || linux

package codexlaunch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/codexidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/codex"
	"github.com/coder/websocket"
)

// Pro S1 finding 5: recovery could publish routing under a different
// CODEX_HOME containing the same thread ID and cwd as the acquired thread.
// Codex review of e56adade (spaced_home): a CODEX_HOME ending in whitespace
// named one home for probes and evidence and another for --remote.
func TestNativeLaunchPublishesOnlyItsAcquiredEndpoint(t *testing.T) {
	for _, scenario := range []string{"publish", "switch_home", "pre_start_version_failure", "wrong_base_root", "hook_review", "recovered_embedded_environment", "recovered_untrusted_directory", "spaced_home", "automatic_reviewer"} {
		t.Run(scenario, func(t *testing.T) {
			for _, key := range []string{"CODEX_EXEC_SERVER_URL", "OPENAI_FEDERATION_RULE_ID", "OPENAI_IDENTITY_TOKEN_FILE"} {
				t.Setenv(key, "")
				_ = os.Unsetenv(key)
			}
			t.Setenv("HOME", t.TempDir())
			project, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			session := filepath.Join(project, "queue")
			if err := fsq.EnsureRootDirs(session); err != nil {
				t.Fatal(err)
			}
			if err := fsq.EnsureAgentDirs(session, "codex"); err != nil {
				t.Fatal(err)
			}
			identity, err := fsq.SnapshotDeliveryRoot(session)
			if err != nil {
				t.Fatal(err)
			}
			root, err := fsq.OpenDeliveryRoot(session, identity)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			// Claude F1: use the real pre-thread/start protocol failure from
			// the reviewer wedge proof, then exercise a later generation.
			hooksTrusted := new(atomic.Bool)
			hooksTrusted.Store(true)
			home := nativeDaemon(t, project, nativeDaemonOptions{initializeVersion: func(sequence int32) string {
				if scenario == "pre_start_version_failure" && sequence == 3 {
					return "0.168.0"
				}
				return "0.167.0"
			}, hooksTrusted: hooksTrusted.Load, spacedHome: scenario == "spaced_home",
				automaticReviewer: scenario == "automatic_reviewer"})
			t.Setenv("CODEX_HOME", home)
			executable := nativeProvider(t, "0.167.0")
			amq, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			nonce := "96969696-9696-4969-8969-969696969696"
			var settings []string
			var initial *launch.InitialInputRequest
			if scenario == "publish" {
				settings = []string{"--model", "gpt-native-test", "--sandbox", "read-only", "--ask-for-approval", "on-request", "-c", "approvals_reviewer=user", "-c", "model_reasoning_effort=low", "--no-alt-screen"}
				text := "Keep the requested settings."
				sum := sha256.Sum256([]byte(text))
				initial = &launch.InitialInputRequest{Kind: launch.InitialInputArgument, Value: text, SHA256: "sha256:" + hex.EncodeToString(sum[:])}
			}
			plan, err := New(executable).PlanFresh(launch.PlanRequest{Handle: "codex", LaunchNonce: nonce, ProjectRoot: project, CommittedArgs: settings, InitialInput: initial,
				SessionRoot: session, Cwd: project, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled})
			if err != nil || !plan.PreSpawnAcquire {
				t.Fatalf("native plan = %#v, %v", plan, err)
			}
			// Live run 2026-11-09: launch said nothing of the daemon's
			// automatic reviewer, which answers every approval before Buzz.
			want := ""
			if scenario == "automatic_reviewer" {
				want = "guardian_subagent"
			}
			if plan.ApprovalReviewer != want {
				t.Fatalf("plan approval reviewer = %q, want %q", plan.ApprovalReviewer, want)
			}
			ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{Handle: plan.Handle, LaunchNonce: nonce,
				Mode: plan.AdapterMode, Provider: launch.CodexProvider, ProviderVersion: launch.CodexDaemonMinimumVersion,
				PreSpawnAcquire: true, Backend: launch.CommandsBackendName, Profile: launch.CommandsProfile().Identity(),
				ProjectRoot: project, SessionRoot: session, Cwd: project, ProviderExecutable: executable, AMQExecutable: amq,
				TargetArgv: plan.Argv, DynamicArgv: plan.DynamicArgv, InitialInput: plan.InitialInput})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := launch.AcquireLease(root, nonce)
			if err != nil {
				t.Fatal(err)
			}
			if err := lease.LockHandles("codex"); err != nil {
				t.Fatal(err)
			}
			if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
				t.Fatal(err)
			}
			if err := launch.WriteConversation(root, lease, launch.ConversationRecord{Version: launch.ConversationVersion,
				Handle: "codex", State: launch.CapturePending, ProviderVersion: launch.CodexDaemonMinimumVersion, LaunchNonce: nonce}); err != nil {
				t.Fatal(err)
			}
			if err := lease.Release(); err != nil {
				t.Fatal(err)
			}
			env := []string{"AM_ROOT=" + session, "AM_BASE_ROOT=" + session, "AM_ME=codex", "AM_ROOT_ID=" + ticket.SessionIdentity, "AM_BASE_ROOT_ID=" + ticket.SessionIdentity}
			// Claude recovery review: inherited base-root pins must not
			// substitute another routing context for the acquired ticket.
			if scenario == "wrong_base_root" {
				env[1] = "AM_BASE_ROOT=" + t.TempDir()
			}
			routingHome := home
			firstRegistration := true
			envelope := launch.ExecutionEnvelope{Cwd: project, AMQExecutable: amq, ProviderExecutable: executable,
				TargetArgv: plan.Argv, Environment: env, AcquireIdentity: func(ticket launch.ExecutionTicket) (launch.CaptureEvidence, error) { return Acquire(root, ticket) },
				RecordIdentity: func(acquired launch.ExecutionTicket) error {
					if (scenario == "recovered_embedded_environment" || scenario == "recovered_untrusted_directory") && firstRegistration {
						firstRegistration = false
						return errors.New("interrupted before routing publication")
					}
					if scenario == "switch_home" {
						routingHome = nativeDaemon(t, project)
						t.Setenv("CODEX_HOME", routingHome)
					}
					if scenario == "hook_review" {
						hooksTrusted.Store(false)
					}
					return RecordIdentity(root, acquired, env)
				}}
			prepared, err := launch.PrepareExecution(root, "codex", nonce, envelope)
			if scenario == "recovered_embedded_environment" {
				if err == nil {
					t.Fatal("expected interrupted first execution")
				}
				t.Setenv("CODEX_EXEC_SERVER_URL", "")
				prepared, err = launch.PrepareExecution(root, "codex", nonce, envelope)
			}
			// Review of daemon resume: a recovered execution skipped the
			// startup admission that a new acquisition runs.
			if scenario == "recovered_untrusted_directory" {
				if err == nil {
					t.Fatal("expected interrupted first execution")
				}
				if err := os.WriteFile(filepath.Join(home, "config.toml"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				prepared, err = launch.PrepareExecution(root, "codex", nonce, envelope)
				if err == nil || !strings.Contains(err.Error(), "directory trust") {
					t.Fatalf("recovered untrusted directory = %#v, %v", prepared, err)
				}
				if _, lookupErr := codexidentity.Lookup("01a1166e-dd8e-77c0-bc3b-a4b7e24e91a6", home); !errors.Is(lookupErr, codexidentity.ErrNone) {
					t.Fatalf("untrusted recovered routing published: %v", lookupErr)
				}
				return
			}
			if scenario == "pre_start_version_failure" {
				if !errors.Is(err, launch.ErrIdentityNotRequested) {
					t.Fatalf("pre-start failure was classified as uncertain: %v", err)
				}
				stored, loadErr := launch.LoadExecutionTicket(root, "codex")
				if loadErr != nil || stored.State != launch.ExecutionPending {
					t.Fatalf("pre-start ticket = %#v, %v", stored, loadErr)
				}
				nextNonce := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
				lease, err := launch.AcquireLease(root, nextNonce)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = lease.Release() }()
				if err := lease.LockHandles("codex"); err != nil {
					t.Fatal(err)
				}
				ticket.LaunchNonce = nextNonce
				if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
					t.Fatalf("a later launch generation cannot write its ticket: %v", err)
				}
				return
			}
			const thread = "01a1166e-dd8e-77c0-bc3b-a4b7e24e91a6"
			if scenario == "recovered_embedded_environment" {
				if err == nil || !strings.Contains(err.Error(), "requires an embedded") {
					t.Fatalf("recovered executor exclusion=%v", err)
				}
				if _, lookupErr := codexidentity.Lookup(thread, home); !errors.Is(lookupErr, codexidentity.ErrNone) {
					t.Fatalf("excluded recovered routing published: %v", lookupErr)
				}
				return
			}
			if scenario == "hook_review" {
				if err == nil || !strings.Contains(err.Error(), "hook review") {
					t.Fatalf("unresolved recovered hook review=%v", err)
				}
				if _, lookupErr := codexidentity.Lookup(thread, home); !errors.Is(lookupErr, codexidentity.ErrNone) {
					t.Fatalf("routing published before hook review: %v", lookupErr)
				}
				return
			}
			if scenario == "wrong_base_root" {
				if err == nil || !strings.Contains(err.Error(), "routing base") {
					t.Fatalf("substituted routing context = %v", err)
				}
				if _, lookupErr := codexidentity.Lookup(thread, home); !errors.Is(lookupErr, codexidentity.ErrNone) {
					t.Fatalf("foreign context published: %v", lookupErr)
				}
				return
			}
			if scenario == "switch_home" {
				if err == nil || !strings.Contains(err.Error(), "endpoint differs from the one this launch planned") {
					t.Fatalf("substituted endpoint = %v", err)
				}
				if _, lookupErr := codexidentity.Lookup(thread, routingHome); !errors.Is(lookupErr, codexidentity.ErrNone) {
					t.Fatalf("foreign routing was published: %v", lookupErr)
				}
				return
			}
			if err != nil || prepared.State != launch.ExecutionAcknowledged {
				t.Fatalf("prepare = %#v, %v", prepared, err)
			}
			if scenario == "publish" {
				// Settings remain in the ticket-owned resume argv while only
				// the acquired thread slot is substituted at execution.
				argv, resolveErr := launch.ResolveExecutionArgv(prepared, env)
				if resolveErr != nil {
					t.Fatal(resolveErr)
				}
				expected := append(daemonTemplate(t, executable, home, project), "--model", "gpt-native-test", "--no-alt-screen", thread, initial.Value)
				if !slices.Equal(argv, expected) {
					t.Fatalf("native settings changed at resume: got %q want %q", argv, expected)
				}
				starts := testDaemonCalls(t, home, "thread/start")
				if len(starts) != 1 || starts[0]["sandbox"] != "read-only" || starts[0]["approvalPolicy"] != "on-request" || starts[0]["approvalsReviewer"] != "user" {
					t.Fatalf("thread/start calls = %+v; want sandbox, approval and reviewer pins", starts)
				}
				config, _ := starts[0]["config"].(map[string]any)
				if config["model_reasoning_effort"] != "low" {
					t.Fatalf("thread/start params = %+v; want effort low", starts[0])
				}
			}
			record, err := codexidentity.Lookup(thread, home)
			if err != nil || record.Root != session || record.Me != "codex" {
				t.Fatalf("published routing = %#v, %v", record, err)
			}
		})
	}
}

// Pro S1 finding 6: inherited exclusions, including empty-but-present
// values, bypassed managed admission while the TUI selector chose embedded.
func TestInheritedExecutorExclusionsRetainEmbeddedPlan(t *testing.T) {
	for _, key := range []string{"CODEX_EXEC_SERVER_URL", "OPENAI_FEDERATION_RULE_ID", "OPENAI_IDENTITY_TOKEN_FILE"} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
	for _, key := range []string{"CODEX_EXEC_SERVER_URL", "OPENAI_FEDERATION_RULE_ID", "OPENAI_IDENTITY_TOKEN_FILE"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "")
			project, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("CODEX_HOME", nativeDaemon(t, project))
			plan, err := New(nativeProvider(t, "0.167.0")).PlanFresh(launch.PlanRequest{Handle: "codex", LaunchNonce: "97979797-9797-4979-8979-979797979797",
				ProjectRoot: project, SessionRoot: project, Cwd: project, AMQExecutable: "/usr/bin/true", ResumePolicy: launch.ResumeEnabled})
			if err != nil || plan.PreSpawnAcquire || plan.TerminalOnlyReason != "the configured executor requires an embedded app-server" {
				t.Fatalf("excluded plan = %#v, %v", plan, err)
			}
		})
	}
}

// daemonTemplate is the daemon seat's argv before its settings: an explicit
// --remote at the control socket of the set CODEX_HOME, canonicalized as
// Codex does, and the update override.
func daemonTemplate(t *testing.T, executable, home, project string) []string {
	t.Helper()
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	return []string{executable, "--remote", "unix://" + filepath.Join(home, "app-server-control", "app-server-control.sock"),
		"-c", "check_for_update_on_startup=false", "resume", "-C", project}
}

var nativeProviders sync.Map

func nativeProvider(t *testing.T, version string) string {
	t.Helper()
	cached, _ := nativeProviders.LoadOrStore(version, sync.OnceValues(func() (string, error) {
		dir, err := os.MkdirTemp("", "amq-native-provider-")
		if err != nil {
			return "", err
		}
		executable := filepath.Join(dir, "codex")
		// resume --help dumps the real lines from `codex resume --help` at 0.167.0.
		// The daemon-attach fixture depends on these tokens for DaemonSeatReason.
		script := "#!/bin/sh\ncase \"$1 $2\" in\n'--version ') echo 'codex-cli " + version + "';;\n'--help ') echo resume;;\n'resume --help') printf '%s\\n' '[SESSION_ID]' '      --remote <ADDR>' '          Accepted forms: `ws://host:port`, `wss://host:port`, `unix://`, or `unix://PATH`.';;\n'login status') exit 0;;\n*) exit 1;;\nesac\n"
		if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
			_ = os.RemoveAll(dir)
			return "", err
		}
		return executable, nil
	}))
	executable, err := cached.(func() (string, error))()
	if err != nil {
		t.Fatal(err)
	}
	return executable
}

// The protocol boundary is the behavior under test: these are real local
// WebSocket connections, including kernel peer identity and routing writes.
type nativeDaemonOptions struct {
	initializeVersion func(int32) string
	// providerVersion is what the CLI script reports in `--version`.
	// "" means 0.167.0.
	providerVersion string
	hooksTrusted    func() bool
	// spacedHome ends the Codex home's name in a space, which Codex keeps.
	spacedHome bool
	// automaticReviewer configures Codex's automatic approvals reviewer.
	automaticReviewer bool
	// networkAccess is the daemon's workspace-write network setting.
	networkAccess bool
	// writableRoots enables a nonempty configured list in config/read.
	writableRoots bool
}

// sharedDaemonDir gives the test its own private daemon socket directory,
// shared by every daemon the test starts.
func sharedDaemonDir(t *testing.T) {
	t.Helper()
	sharedDaemonSocketDirectory = func() (string, error) { return sharedDaemonDirectory, nil }
}

// The package tests run serially. Their daemons have independent socket names,
// so one fixed private directory avoids recreating identical socket storage
// for every scenario without sharing daemon or conversation state.
var sharedDaemonDirectory string

func TestMain(m *testing.M) {
	code := 1
	defer func() {
		nativeProviders.Range(func(_, cached any) bool {
			if executable, err := cached.(func() (string, error))(); err == nil {
				_ = os.RemoveAll(filepath.Dir(executable))
			}
			return true
		})
		_ = os.RemoveAll(sharedDaemonDirectory)
		os.Exit(code)
	}()
	dir, err := os.MkdirTemp("/tmp", "amq-sd-")
	if err == nil {
		sharedDaemonDirectory, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return
	}
	code = m.Run()
}

type recordedDaemonCall struct {
	method string
	params map[string]any
}

var (
	recordedDaemonCalls = map[*testing.T]map[string][]recordedDaemonCall{}
	recordedCallsMu     sync.Mutex
)

// testDaemonCalls returns the daemon calls of one test on one socket.
func testDaemonCalls(t *testing.T, home, method string) []map[string]any {
	t.Helper()
	recordedCallsMu.Lock()
	defer recordedCallsMu.Unlock()
	var out []map[string]any
	for _, call := range recordedDaemonCalls[t][home] {
		if call.method == method {
			out = append(out, call.params)
		}
	}
	return out
}

func nativeDaemon(t *testing.T, cwd string, options ...nativeDaemonOptions) string {
	var initializes atomic.Int32
	t.Helper()
	pattern := "amq-native-"
	if len(options) != 0 && options[0].spacedHome {
		pattern = "amq-native-* "
	}
	home, err := os.MkdirTemp("/tmp", pattern)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	control := filepath.Join(home, "app-server-control")
	if err := os.Mkdir(control, 0o700); err != nil {
		t.Fatal(err)
	}
	// A real daemon listens on a private socket and links the control path
	// to it; Codex attaches an explicit --remote to it only in that shape.
	sharedDaemonDir(t)
	private, err := daemonLinkTarget(filepath.Join(control, "app-server-control.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n", cwd)), 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", private)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, filepath.Join(control, "app-server-control.sock")); err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			_, raw, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var request struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(raw, &request) != nil || len(request.ID) == 0 {
				continue
			}
			var params map[string]any
			_ = json.Unmarshal(request.Params, &params)
			recordedCallsMu.Lock()
			if recordedDaemonCalls[t] == nil {
				recordedDaemonCalls[t] = map[string][]recordedDaemonCall{}
			}
			recordedDaemonCalls[t][home] = append(recordedDaemonCalls[t][home], recordedDaemonCall{request.Method, params})
			recordedCallsMu.Unlock()
			result := any(map[string]any{})
			switch request.Method {
			case "initialize":
				version := "0.167.0"
				sequence := initializes.Add(1)
				if len(options) != 0 && options[0].initializeVersion != nil {
					version = options[0].initializeVersion(sequence)
				}
				result = map[string]any{"userAgent": "codex/" + version}
			case "hooks/list":
				hooks := []any{}
				if len(options) != 0 && options[0].hooksTrusted != nil && !options[0].hooksTrusted() {
					hooks = append(hooks, map[string]any{"trustStatus": "untrusted"})
				}
				result = map[string]any{"data": []any{map[string]any{"cwd": cwd, "hooks": hooks}}}
			case "configRequirements/read":
				result = map[string]any{"requirements": nil}
			case "config/read":
				write := map[string]any{"network_access": len(options) != 0 && options[0].networkAccess}
				if len(options) != 0 && options[0].writableRoots {
					write["writable_roots"] = []any{"/work"}
				}
				config := map[string]any{"features": map[string]bool{}, "sandbox_workspace_write": write}
				if len(options) != 0 && options[0].automaticReviewer {
					config["approvals_reviewer"] = "guardian_subagent"
				}
				result = map[string]any{"config": config}
			case "thread/start", "thread/read", "thread/resume":
				result = map[string]any{"thread": map[string]any{"id": "01a1166e-dd8e-77c0-bc3b-a4b7e24e91a6", "cwd": cwd},
					"sandbox":        map[string]any{"type": map[string]string{"read-only": "readOnly", "workspace-write": "workspaceWrite"}[fmt.Sprint(params["sandbox"])]},
					"approvalPolicy": params["approvalPolicy"], "approvalsReviewer": params["approvalsReviewer"]}
				if cfg, ok := params["config"].(map[string]any); ok {
					result.(map[string]any)["reasoningEffort"] = cfg["model_reasoning_effort"]
				}
			}
			reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
			if conn.Write(context.Background(), websocket.MessageText, reply) != nil {
				return
			}
		}
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		recordedCallsMu.Lock()
		delete(recordedDaemonCalls, t)
		recordedCallsMu.Unlock()
	})
	return home
}

// Pro S1 review R1: resume planning probed an executable after static
// containment validation had already rejected it as repository-controlled.
// Review of daemon resume: fresh planning and a daemon-captured conversation
// probed it too.
func TestRejectedProviderIsNeverExecuted(t *testing.T) {
	for _, key := range []string{"CODEX_EXEC_SERVER_URL", "OPENAI_FEDERATION_RULE_ID", "OPENAI_IDENTITY_TOKEN_FILE"} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
	for _, row := range []struct {
		name   string
		fresh  bool
		source launch.CaptureEvidenceSource
	}{{"fresh", true, ""}, {"embedded resume", false, ""}, {"daemon resume", false, launch.CodexDaemonThreadV1}} {
		t.Run(row.name, func(t *testing.T) {
			project := t.TempDir()
			t.Setenv("CODEX_HOME", nativeDaemon(t, project))
			executable := filepath.Join(project, "codex")
			sentinel := filepath.Join(project, "executed")
			if err := os.WriteFile(executable, []byte("#!/bin/sh\ntouch '"+sentinel+"'\nexit 1\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			request := launch.PlanRequest{Handle: "codex", LaunchNonce: "98989898-9898-4989-8989-989898989898",
				ProjectRoot: project, SessionRoot: project, Cwd: project, AMQExecutable: "/usr/bin/true", ResumePolicy: launch.ResumeEnabled}
			var err error
			if row.fresh {
				_, err = New(executable).PlanFresh(request)
			} else {
				_, err = New(executable).PlanResume(launch.ResumeRequest{PlanRequest: request,
					Conversation: launch.ConversationIdentity{Provider: launch.CodexProvider, ID: "01a1166e-dd8e-77c0-bc3b-a4b7e24e91a6"},
					Capture:      launch.ConversationCapture{Source: row.source}})
			}
			if err == nil || !strings.Contains(err.Error(), "inside the project") {
				t.Fatalf("refusal = %v", err)
			}
			if _, err := os.Stat(sentinel); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("rejected provider was executed: %v", err)
			}
		})
	}
}

// Pro S1 finding 4: Prepare omitted the wrapper while selecting native mode,
// so repeated Apply could never reproduce the retained embedded plan.
func TestPublicPrepareRetainsEmbeddedWrappedCodexPlan(t *testing.T) {
	for _, key := range []string{"CODEX_EXEC_SERVER_URL", "OPENAI_FEDERATION_RULE_ID", "OPENAI_IDENTITY_TOKEN_FILE"} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", nativeDaemon(t, project))
	executable := nativeProvider(t, "0.167.0")
	wrapper := filepath.Join(t.TempDir(), "wrapper")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The base uses the same resolved form as the project: on macOS t.TempDir
	// is under /var, a symlink to /private/var (macOS CI on PR #1402).
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"root": base})
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	amq, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	store, err := launch.OpenTrustStoreForBase(t.TempDir(), project, base)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := launch.Prepare(context.Background(), launch.PrepareRequest{
		Target:        launch.PrepareTarget{ProjectRoot: project, BaseRoot: base, SessionRoot: filepath.Join(base, "collab"), Session: "collab"},
		SubjectSchema: launch.SubjectSchemaV2, Launcher: launch.LauncherCommands, IntentDigest: "sha256:" + strings.Repeat("a", 64),
		Participants: []launch.PrepareParticipant{{Handle: "codex", Provider: launch.CodexProvider, Executable: executable, Runnable: true, Cwd: project,
			ResumePolicy: launch.ResumeEnabled, Wrapper: &launch.Wrapper{Executable: wrapper}}},
	}, launch.PrepareDependencies{Backends: map[string]launch.Backend{launch.LauncherCommands: launch.Commands{}}, AMQPath: amq, TrustStore: store,
		AdapterFor: func(provider, executable string) launch.HarnessAdapter { return New(executable) }})
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.Participants) != 1 || prepared.Participants[0].Command == nil {
		t.Fatalf("missing wrapped plan: %#v", prepared)
	}
	argv := prepared.Participants[0].Command.Argv
	if len(argv) < 3 || argv[0] != wrapper || argv[1] != executable || argv[2] != "-c" {
		t.Fatalf("wrapper was omitted from embedded admission: %q", argv)
	}
}

// A configuration or search pin stays embedded, and sandbox/approval
// settings the Codex TUI refuses on a daemon resume do too.
func TestSettingsADaemonSeatCannotCarryKeepEmbeddedExecution(t *testing.T) {
	cases := []struct {
		name          string
		args          []string
		network       bool
		writableRoots bool
		reason        string
	}{
		{name: "search", args: []string{"--search"}, reason: "--search requires verified TUI resume equivalence"},
		{name: "mailbox writable root", args: []string{"-c", "sandbox_workspace_write.writable_roots=[]", "--sandbox", "workspace-write"}, writableRoots: true, reason: "the Codex daemon's configuration sets sandbox_workspace_write.writable_roots; a daemon seat cannot pin an empty list"},
		{name: "daemon network mismatch", args: []string{"-c", "sandbox_workspace_write.network_access=false"}, network: true, reason: "the Codex daemon's configuration sets sandbox_workspace_write.network_access=true; a daemon seat cannot pin another value"},
	}
	for _, key := range []string{"CODEX_EXEC_SERVER_URL", "OPENAI_FEDERATION_RULE_ID", "OPENAI_IDENTITY_TOKEN_FILE"} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			project, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("CODEX_HOME", nativeDaemon(t, project, nativeDaemonOptions{networkAccess: c.network, writableRoots: c.writableRoots}))
			plan, err := New(nativeProvider(t, "0.167.0")).PlanFresh(launch.PlanRequest{Handle: "codex", LaunchNonce: "adadadad-adad-4dad-8dad-adadadadadad",
				ProjectRoot: project, SessionRoot: project, Cwd: project, AMQExecutable: "/usr/bin/true", ResumePolicy: launch.ResumeEnabled, CommittedArgs: c.args})
			if err != nil || plan.PreSpawnAcquire || plan.TerminalOnlyReason != c.reason {
				t.Fatalf("unverified native settings=%#v, %v", plan, err)
			}
			if !slices.Equal(plan.Argv[1:1+len(c.args)], c.args) {
				t.Fatalf("embedded settings changed: %q", plan.Argv)
			}
		})
	}
}

// A conversation acquired on the daemon resumes there under a new launch
// generation: same thread, admitted settings, routing published again.
func TestDaemonBoundCodexConversationResumesOnTheDaemon(t *testing.T) {
	root, project, executable, amq := nativeSeat(t)
	const thread = "01a1166e-dd8e-77c0-bc3b-a4b7e24e91a6"
	fresh, err := New(executable).PlanFresh(launch.PlanRequest{Handle: "codex", LaunchNonce: "96969696-9696-4969-8969-969696969696", ProjectRoot: project,
		SessionRoot: root.Base(), Cwd: project, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled})
	if err != nil || !fresh.PreSpawnAcquire {
		t.Fatalf("fresh plan = %#v, %v", fresh, err)
	}
	executeNative(t, root, fresh, true)
	conversation, err := launch.LoadConversation(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	capture, err := launch.ReadConversationCapture(root, conversation)
	if err != nil {
		t.Fatal(err)
	}
	settings := []string{"--model", "gpt-native-test", "--sandbox", "workspace-write", "--no-alt-screen"}
	resumed, err := New(executable).PlanResume(launch.ResumeRequest{PlanRequest: launch.PlanRequest{Handle: "codex", LaunchNonce: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		ProjectRoot: project, SessionRoot: root.Base(), Cwd: project, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled, CommittedArgs: settings},
		Conversation: conversation.Identity, Capture: capture})
	if err != nil || !resumed.PreSpawnAcquire || resumed.TerminalOnlyReason != "" {
		t.Fatalf("daemon-bound conversation resumed embedded: %#v, %v", resumed, err)
	}
	prepared, argv := executeNative(t, root, resumed, false)
	expected := append(append(daemonTemplate(t, executable, os.Getenv("CODEX_HOME"), project), "--model", "gpt-native-test", "--no-alt-screen"), thread)
	if prepared.ConversationID != thread || !slices.Equal(argv, expected) {
		t.Fatalf("resume argv = %q (thread %s), want %q", argv, prepared.ConversationID, expected)
	}
	resumes := testDaemonCalls(t, os.Getenv("CODEX_HOME"), "thread/resume")
	if len(resumes) != 1 || resumes[0]["sandbox"] != "workspace-write" || resumes[0]["threadId"] != thread {
		t.Fatalf("pinned resume calls = %+v; want %s with its sandbox", resumes, thread)
	}
	seenResume, foundUnsubAfterResume := false, false
	for _, call := range recordedDaemonCalls[t][os.Getenv("CODEX_HOME")] {
		if call.method == "thread/resume" {
			seenResume = true
		}
		if call.method == "thread/unsubscribe" && seenResume {
			foundUnsubAfterResume = true
		}
	}
	if !foundUnsubAfterResume {
		t.Fatalf("the pinned thread was not left unsubscribed: resumes=%+v all calls=%+v", resumes, recordedDaemonCalls[t])
	}
	if after, err := launch.LoadConversation(root, "codex"); err != nil || after.LaunchNonce != conversation.LaunchNonce || !slices.Equal(after.EvidenceRefs, conversation.EvidenceRefs) {
		t.Fatalf("resume rewrote the daemon binding: %#v, %v", after, err)
	}
	if record, err := codexidentity.Lookup(thread, os.Getenv("CODEX_HOME")); err != nil || record.Me != "codex" {
		t.Fatalf("resumed routing = %#v, %v", record, err)
	}
}

// Review of daemon resume: resume checked the daemon version on one connection
// and read the thread on another, so a daemon that answered the thread read at
// another version was bound.
func TestDaemonResumeReadsItsThreadAtTheVerifiedVersion(t *testing.T) {
	var last, replacedFrom atomic.Int32
	root, project, executable, amq := nativeSeat(t, nativeDaemonOptions{initializeVersion: func(sequence int32) string {
		if from := replacedFrom.Load(); from != 0 && sequence >= from {
			return "0.168.0"
		}
		last.Store(sequence)
		return "0.167.0"
	}})
	fresh, err := New(executable).PlanFresh(launch.PlanRequest{Handle: "codex", LaunchNonce: "96969696-9696-4969-8969-969696969696", ProjectRoot: project,
		SessionRoot: root.Base(), Cwd: project, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled})
	if err != nil {
		t.Fatal(err)
	}
	executeNative(t, root, fresh, true)
	conversation, err := launch.LoadConversation(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	capture, err := launch.ReadConversationCapture(root, conversation)
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := New(executable).PlanResume(launch.ResumeRequest{PlanRequest: launch.PlanRequest{Handle: "codex", LaunchNonce: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		ProjectRoot: project, SessionRoot: root.Base(), Cwd: project, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled},
		Conversation: conversation.Identity, Capture: capture})
	if err != nil || !resumed.PreSpawnAcquire {
		t.Fatalf("resume plan = %#v, %v", resumed, err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{Handle: "codex", LaunchNonce: resumed.LaunchNonce,
		Mode: resumed.AdapterMode, Provider: launch.CodexProvider, ProviderVersion: launch.CodexDaemonMinimumVersion, ConversationID: resumed.ConversationID,
		PreSpawnAcquire: true, Backend: launch.CommandsBackendName, Profile: launch.CommandsProfile().Identity(),
		ProjectRoot: project, SessionRoot: root.Base(), Cwd: project, ProviderExecutable: executable, AMQExecutable: amq,
		TargetArgv: resumed.Argv, DynamicArgv: resumed.DynamicArgv})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := launch.AcquireLease(root, resumed.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("codex"); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	// Acquisition checks startup admission on the next session; the daemon
	// answers every later session, including the thread read, as 0.168.0.
	replacedFrom.Store(last.Load() + 2)
	env := []string{"AM_ROOT=" + root.Base(), "AM_BASE_ROOT=" + root.Base(), "AM_ME=codex", "AM_ROOT_ID=" + ticket.SessionIdentity, "AM_BASE_ROOT_ID=" + ticket.SessionIdentity}
	_, err = launch.PrepareExecution(root, "codex", resumed.LaunchNonce, launch.ExecutionEnvelope{Cwd: project, AMQExecutable: amq,
		ProviderExecutable: executable, TargetArgv: resumed.Argv, Environment: env,
		AcquireIdentity: func(ticket launch.ExecutionTicket) (launch.CaptureEvidence, error) { return Acquire(root, ticket) },
		RecordIdentity:  func(acquired launch.ExecutionTicket) error { return RecordIdentity(root, acquired, env) }})
	if err == nil || !strings.Contains(err.Error(), `does not match "0.167.0"`) {
		t.Fatalf("resume bound a thread read at an unverified daemon version: %v", err)
	}
	if stored, loadErr := launch.LoadExecutionTicket(root, "codex"); loadErr != nil || stored.State != launch.ExecutionPending || len(stored.EvidenceRefs) != 0 {
		t.Fatalf("resume acquired its thread before the version check: %#v, %v (%v)", stored, loadErr, err)
	}
}

// Each conversation keeps its backend. A daemon conversation that cannot
// resume on its capturing daemon is refused, never moved to embedded.
func TestCodexResumeKeepsItsBackend(t *testing.T) {
	for _, row := range []struct {
		name, thread, reason string
		source               launch.CaptureEvidenceSource
		elsewhere, untrusted bool
	}{
		{"embedded conversation", "01a1166e-dd8e-77c0-bc3b-a4b7e24e91a6", "this conversation runs on an embedded app-server", "codex_notify_v1", false, false},
		// Review of daemon resume: an unproven daemon thread resumed embedded.
		{"thread unknown to the daemon", "01a1166e-dd8e-77c0-bc3b-a4b7e24e91a7", "cannot prove its thread", launch.CodexDaemonThreadV1, false, false},
		// Review of daemon resume: another endpoint answering with the same
		// thread was accepted, and an ineligible seat skipped the endpoint check.
		{"another endpoint", "01a1166e-dd8e-77c0-bc3b-a4b7e24e91a6", "the Codex daemon endpoint changed since this conversation was captured", launch.CodexDaemonThreadV1, true, true},
		// Codex review of 0725fd2c: an ineligible daemon conversation resumed
		// embedded, where another rollout store may serve the same thread id.
		{"ineligible daemon conversation", "01a1166e-dd8e-77c0-bc3b-a4b7e24e91a6", "directory trust", launch.CodexDaemonThreadV1, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, project, executable, amq := nativeSeat(t)
			home, err := filepath.EvalSymlinks(os.Getenv("CODEX_HOME"))
			if err != nil {
				t.Fatal(err)
			}
			if row.untrusted {
				if err := os.WriteFile(filepath.Join(home, "config.toml"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if row.elsewhere {
				home = filepath.Join(t.TempDir(), "codex-home")
			}
			capture := launch.ConversationCapture{Source: row.source}
			if row.source == launch.CodexDaemonThreadV1 {
				capture.Socket = filepath.Join(home, "app-server-control", "app-server-control.sock")
			}
			plan, err := New(executable).PlanResume(launch.ResumeRequest{PlanRequest: launch.PlanRequest{Handle: "codex", LaunchNonce: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
				ProjectRoot: project, SessionRoot: root.Base(), Cwd: project, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled},
				Conversation: launch.ConversationIdentity{Provider: launch.CodexProvider, ID: row.thread}, Capture: capture})
			if row.source == launch.CodexDaemonThreadV1 {
				if !errors.Is(err, launch.ErrCodexConversationProvenance) || !strings.Contains(err.Error(), row.reason) {
					t.Fatalf("unproven daemon conversation = %#v, %v", plan, err)
				}
				return
			}
			if err != nil || plan.PreSpawnAcquire || plan.TerminalOnlyReason != row.reason || plan.Argv[len(plan.Argv)-1] != row.thread {
				t.Fatalf("resume plan = %#v, %v", plan, err)
			}
		})
	}
}

func nativeSeat(t *testing.T, options ...nativeDaemonOptions) (*fsq.DeliveryRoot, string, string, string) {
	t.Helper()
	for _, key := range []string{"CODEX_EXEC_SERVER_URL", "OPENAI_FEDERATION_RULE_ID", "OPENAI_IDENTITY_TOKEN_FILE"} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
	t.Setenv("HOME", t.TempDir())
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(project, "queue")
	if err := fsq.EnsureRootDirs(session); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(session)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(session, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	t.Setenv("CODEX_HOME", nativeDaemon(t, project, options...))
	amq, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	version := "0.167.0"
	for _, o := range options {
		if o.providerVersion != "" {
			version = o.providerVersion
			break
		}
	}
	return root, project, nativeProvider(t, version), amq
}

func executeNativeAtVersion(t *testing.T, root *fsq.DeliveryRoot, plan launch.AgentPlan, version string, fresh bool) (launch.ExecutionTicket, []string) {
	t.Helper()
	amq, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{Handle: plan.Handle, LaunchNonce: plan.LaunchNonce,
		Mode: plan.AdapterMode, Provider: launch.CodexProvider, ProviderVersion: version, ConversationID: plan.ConversationID,
		PreSpawnAcquire: true, Backend: launch.CommandsBackendName, Profile: launch.CommandsProfile().Identity(),
		ProjectRoot: plan.Cwd, SessionRoot: root.Base(), Cwd: plan.Cwd, ProviderExecutable: plan.Argv[0], AMQExecutable: amq,
		TargetArgv: plan.Argv, DynamicArgv: plan.DynamicArgv})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := launch.AcquireLease(root, plan.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(plan.Handle); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if fresh {
		if err := launch.WriteConversation(root, lease, launch.ConversationRecord{Version: launch.ConversationVersion,
			Handle: plan.Handle, State: launch.CapturePending, ProviderVersion: version, LaunchNonce: plan.LaunchNonce}); err != nil {
			t.Fatal(err)
		}
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	env := []string{"AM_ROOT=" + root.Base(), "AM_BASE_ROOT=" + root.Base(), "AM_ME=" + plan.Handle, "AM_ROOT_ID=" + ticket.SessionIdentity, "AM_BASE_ROOT_ID=" + ticket.SessionIdentity}
	prepared, err := launch.PrepareExecution(root, plan.Handle, plan.LaunchNonce, launch.ExecutionEnvelope{Cwd: plan.Cwd, AMQExecutable: amq,
		ProviderExecutable: plan.Argv[0], TargetArgv: plan.Argv, Environment: env, AcquireIdentity: func(ticket launch.ExecutionTicket) (launch.CaptureEvidence, error) { return Acquire(root, ticket) },
		RecordIdentity: func(acquired launch.ExecutionTicket) error { return RecordIdentity(root, acquired, env) }})
	if err != nil || prepared.State != launch.ExecutionAcknowledged {
		t.Fatalf("prepare = %#v, %v", prepared, err)
	}
	argv, err := launch.ResolveExecutionArgv(prepared, env)
	if err != nil {
		t.Fatal(err)
	}
	return prepared, argv
}

// executeNative writes plan's ticket, as reconcile does, and runs the managed
// execution boundary to its resolved provider argv.
func executeNative(t *testing.T, root *fsq.DeliveryRoot, plan launch.AgentPlan, fresh bool) (launch.ExecutionTicket, []string) {
	return executeNativeAtVersion(t, root, plan, launch.CodexDaemonMinimumVersion, fresh)
}

// Regression for bead r4uc. A strict release at or above the floor is
// admitted when the running Codex confirms --remote for unix://PATH and
// the daemon's reported release matches. Pre-fix, the admission refused any
// provider release above the floor.
func TestManagedSeatBindsDaemonOnNewerCodexRelease(t *testing.T) {
	root, project, executable, amq := nativeSeat(t, nativeDaemonOptions{providerVersion: "0.169.0", initializeVersion: func(int32) string { return "0.169.0" }})
	plan, err := New(executable).PlanFresh(launch.PlanRequest{Handle: "codex", LaunchNonce: "96969696-9696-4969-8969-969696969696", ProjectRoot: project,
		SessionRoot: root.Base(), Cwd: project, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.PreSpawnAcquire {
		t.Fatalf("PlanFresh on CLI 0.169.0 must admit PreSpawnAcquire; TerminalOnlyReason=%q", plan.TerminalOnlyReason)
	}
	if plan.TerminalOnlyReason != "" {
		t.Fatalf("TerminalOnlyReason on a supported strict release must be empty, got %q", plan.TerminalOnlyReason)
	}
	ticket, argv := executeNativeAtVersion(t, root, plan, "0.169.0", true)
	if ticket.State != launch.ExecutionAcknowledged {
		t.Fatalf("executeNative ticket state = %q; want ExecutionAcknowledged", ticket.State)
	}
	expected := daemonTemplate(t, executable, os.Getenv("CODEX_HOME"), project)
	conversation, err := launch.LoadConversation(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	expected = append(expected, conversation.Identity.ID)
	if !slices.Equal(argv, expected) {
		t.Fatalf("argv = %q, want the daemon template and the thread %q", argv, expected)
	}
}

// Two refusals the floor launch must give as reasons. Each row asserts the
// precise text of the refusal and that the seat stays terminal-only.
func TestManagedSeatStaysTerminalOnlyBelowFloorOrOnReleaseSkew(t *testing.T) {
	t.Run("CLI below the floor", func(t *testing.T) {
		root, project, executable, amq := nativeSeat(t, nativeDaemonOptions{providerVersion: "0.166.0"})
		plan, err := New(executable).PlanFresh(launch.PlanRequest{Handle: "codex", LaunchNonce: "96969696-9696-4969-8969-969696969696", ProjectRoot: project,
			SessionRoot: root.Base(), Cwd: project, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled})
		if err != nil {
			t.Fatal(err)
		}
		if plan.PreSpawnAcquire {
			t.Fatal("PreSpawnAcquire must be false on a CLI below the floor")
		}
		wantReason := "Codex 0.166.0 is not a release at or above " + launch.CodexDaemonMinimumVersion + ", the first whose --remote attaches a seat to the local daemon"
		if plan.TerminalOnlyReason != wantReason {
			t.Fatalf("TerminalOnlyReason = %q; want %q", plan.TerminalOnlyReason, wantReason)
		}
	})
	t.Run("a CLI newer than the daemon is admitted", func(t *testing.T) {
		root, project, executable, amq := nativeSeat(t, nativeDaemonOptions{providerVersion: "0.169.0", initializeVersion: func(int32) string { return "0.167.0" }})
		plan, err := New(executable).PlanFresh(launch.PlanRequest{Handle: "codex", LaunchNonce: "96969696-9696-4969-8969-969696969696", ProjectRoot: project,
			SessionRoot: root.Base(), Cwd: project, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled})
		if err != nil {
			t.Fatal(err)
		}
		if !plan.PreSpawnAcquire {
			t.Fatalf("CLI newer than daemon is normal when the daemon self-updates; got PreSpawnAcquire=false and reason %q", plan.TerminalOnlyReason)
		}
		if plan.TerminalOnlyReason != "" {
			t.Fatalf("TerminalOnlyReason must be empty after the floor rule change: %q", plan.TerminalOnlyReason)
		}
	})
	t.Run("daemon below the floor is refused", func(t *testing.T) {
		root, project, executable, amq := nativeSeat(t, nativeDaemonOptions{initializeVersion: func(int32) string { return "0.166.0" }})
		plan, err := New(executable).PlanFresh(launch.PlanRequest{Handle: "codex", LaunchNonce: "96969696-9696-4969-8969-969696969696", ProjectRoot: project,
			SessionRoot: root.Base(), Cwd: project, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled})
		if err != nil {
			t.Fatal(err)
		}
		if plan.PreSpawnAcquire {
			t.Fatal("PreSpawnAcquire must be false on a daemon below the floor")
		}
		wantReason := "the running Codex daemon reports release \"0.166.0\"; AMQ needs " + launch.CodexDaemonMinimumVersion + " or later"
		if plan.TerminalOnlyReason != wantReason {
			t.Fatalf("TerminalOnlyReason = %q; want %q", plan.TerminalOnlyReason, wantReason)
		}
	})
}

// Regression for bead s4ud: the daemon self-updates, so after a restart it
// may report a newer release than the seat CLI. That is normal, not a
// refusal. CLI floor 0.167.0, daemon package 0.169.0 must still reach the
// daemon template. Pre-fix on main, admission returns
// "restart the daemon so both run one release" and the seat is terminal.
func TestManagedSeatBindsWhenDaemonIsNewerThanCLI(t *testing.T) {
	root, project, executable, amq := nativeSeat(t, nativeDaemonOptions{providerVersion: "0.167.0", initializeVersion: func(int32) string { return "0.169.0" }})
	plan, err := New(executable).PlanFresh(launch.PlanRequest{Handle: "codex", LaunchNonce: "96969696-9696-4969-8969-969696969696", ProjectRoot: project,
		SessionRoot: root.Base(), Cwd: project, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.PreSpawnAcquire {
		t.Fatalf("CLI 0.167.0 daemon 0.169.0 must admit PreSpawnAcquire; TerminalOnlyReason=%q", plan.TerminalOnlyReason)
	}
	if plan.TerminalOnlyReason != "" {
		t.Fatalf("TerminalOnlyReason must be empty, got %q", plan.TerminalOnlyReason)
	}
	ticket, argv := executeNativeAtVersion(t, root, plan, "0.167.0", true)
	if ticket.State != launch.ExecutionAcknowledged {
		t.Fatalf("executeNative ticket state = %q; want ExecutionAcknowledged", ticket.State)
	}
	expected := daemonTemplate(t, executable, os.Getenv("CODEX_HOME"), project)
	conversation, err := launch.LoadConversation(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	expected = append(expected, conversation.Identity.ID)
	if !slices.Equal(argv, expected) {
		t.Fatalf("argv = %q, want the daemon template and the thread %q", argv, expected)
	}
}
