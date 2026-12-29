package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/codexlaunch"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/codex"
)

// coopWakeHarness names the harness the wake types into, for its --harness:
// the harness of the managed launch's provider when there is one, else the
// binary's harness, or "other" for a program the table does not know, which
// gets generic wake behavior instead of a guess from the handle.
func coopWakeHarness(terminal harness.Facts, managedProvider string) string {
	if managedProvider != "" {
		return launch.HarnessForProvider(managedProvider)
	}
	return terminal.Name
}

// managedInvocation names what a managed launch ticket runs, for the
// identity record. The ticket's provider executable is symlink-resolved, so
// its basename can be a version directory or a script name; the harness
// comes from the provider's built-in adapter, else from the provider's
// unresolved path in the target argv, after the wrapper prefix.
func managedInvocation(ticket launch.ExecutionTicket) harness.Invocation {
	facts := agentidentity.LaunchFacts{Cwd: ticket.Cwd}
	if ticket.Launch != nil {
		facts.Role = ticket.Launch.Role
		facts.Model = ticket.Launch.Model
	}
	inv := harness.Invocation{Harness: launch.HarnessForProvider(ticket.Provider)}
	if facts != (agentidentity.LaunchFacts{}) {
		inv.Launch = &facts
	}
	providerIndex := 0
	if ticket.Wrapper != nil {
		inv.Wrapper = harness.WrapperName(ticket.Wrapper.Executable)
		providerIndex = len(ticket.Wrapper.Args) + 1
	}
	inv.UserAlias = ticket.PiAlias()
	if inv.Harness == harness.Other && providerIndex < len(ticket.TargetArgv) {
		facts, _ := harness.ForExecutable(ticket.TargetArgv[providerIndex])
		inv.Harness = facts.Name
	}
	return inv
}

// coopWakeInjectMode is the mode coop exec starts its wake with: the
// person's choice, else the harness's.
func coopWakeInjectMode(requested, wakeHarness string) string {
	if requested != "" && requested != wakeInjectModeAuto {
		return requested
	}
	return harness.Lookup(wakeHarness).WakeInjectMode
}

func agentArgsPreventAutoName(facts harness.Facts, args []string) bool {
	return launch.ArgsHaveNameFlag(args) || launch.ArgsHaveResume(args, facts.Resume)
}

func coopNamedSessionLabel(session, handle string) string {
	if session == "" {
		return handle
	}
	return session + "/" + handle
}

// coopNamedChoice is whether coop exec names the spawned CLI session, and
// whether the flag, the environment, or the launch config asked for it.
type coopNamedChoice struct {
	enabled, explicit bool
	// daemonless keeps a Codex launch off a named daemon thread: a seat
	// whose startup screen may show runs its own app-server.
	daemonless bool
}

func resolveCoopNamedEnabled(fsFlagVisited bool, flagValue bool) (coopNamedChoice, error) {
	if fsFlagVisited {
		return coopNamedChoice{enabled: flagValue, explicit: true}, nil
	}
	if raw, ok := os.LookupEnv("AMQ_COOP_NAMED"); ok {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "0", "false", "off", "no":
			return coopNamedChoice{explicit: true}, nil
		case "1", "true", "on", "yes":
			return coopNamedChoice{enabled: true, explicit: true}, nil
		default:
			return coopNamedChoice{}, UsageError("AMQ_COOP_NAMED must be 0 or 1")
		}
	}
	config, present, err := loadProjectLaunchConfig()
	if err != nil {
		return coopNamedChoice{}, err
	}
	if present && config.Named != nil {
		return coopNamedChoice{enabled: *config.Named, explicit: true}, nil
	}
	return coopNamedChoice{enabled: true}, nil
}

func coopNamedTUICommand(binaryBase, me string) string {
	switch facts, _ := harness.ForExecutable(binaryBase); facts.Name {
	case harness.Pi:
		return "/name " + me
	default:
		return "/rename " + me
	}
}

func coopNamedTUIManualReminder(name, binaryBase, reason string) string {
	return fmt.Sprintf(
		"warning: unable to set or confirm the %s CLI display name %q (%s); this affects only the CLI display name; enter %q manually",
		filepath.Base(binaryBase), name, reason, coopNamedTUICommand(binaryBase, name),
	)
}

// codexDaemonNamingTimeout bounds the daemon calls made before exec. They
// take about 2 s, and up to 30 s while the daemon starts other sessions
// (measured on codex-cli 0.160.1).
const codexDaemonNamingTimeout = codex.ThreadStartTimeout

// codexDaemonNamingNotice is how long naming runs before coop exec says why
// the launch waits.
const codexDaemonNamingNotice = 3 * time.Second

// codexBackend is where a Codex TUI runs: on its own embedded app-server,
// on the shared managed daemon, or where AMQ cannot tell.
type codexBackend int

const (
	codexEmbedded codexBackend = iota
	codexOnDaemon
	codexBackendUnknown
)

// codexEmbeddedFlags and -p/--profile make a codex-cli 0.160 TUI run its own
// app-server (tui/src/daemon_startup.rs exclusion; --search becomes a -c
// override, startup_orchestration.rs:54-58), so the rollout path can name it.
var codexEmbeddedFlags = map[string]bool{
	"--no-daemon": true, "--oss": true, "--search": true, "--approve-for-me": true,
	"--not-so-yolo": true, "--strict-config": true, "--dangerously-bypass-hook-trust": true,
}

// codexValueOptions take a value (tui/src/cli.rs, utils/cli shared_options.rs
// and config_override.rs); codexFlagOptions take none. Any other option, -i
// (one or more values), and --remote (an app-server AMQ does not see) leave
// the backend unknown.
var (
	codexValueOptions = map[string]bool{
		"-m": true, "--model": true, "-a": true, "--ask-for-approval": true, "-s": true, "--sandbox": true,
		"-C": true, "--cd": true, "--add-dir": true, "-p": true, "--profile": true, "--local-provider": true,
		"-c": true, "--config": true, "--enable": true, "--disable": true,
	}
	codexFlagOptions = map[string]bool{
		"--no-alt-screen": true, "--yolo": true, "--dangerously-bypass-approvals-and-sandbox": true,
	}
	// codexGatingFeatures decide the backend or the daemon path; an override
	// of one on the command line is not in the effective-feature probe.
	codexGatingFeatures = map[string]bool{
		"daemon_auto_start": true, "bedrock_setup_wizard": true, "terminal_visualization_instructions": true,
	}
)

// codexDaemonFeatures are the features a -c, --enable or --disable may set
// with the TUI still on the daemon (codex-cli 0.160 daemon_startup.rs:84-105).
var codexDaemonFeatures = map[string]bool{
	"daemon_auto_start": true, "worktrees": true, "transcript_v2": true, "realtime_conversation": true,
	"standalone_web_search": true, "api_key_model_discovery": true, "code_mode_host": true,
	"auth_elicitation": true, "mcp_oauth_refresh_coordination": true, "remote_models": true,
	"request_rule": true, "responses_websockets_v2": true, "workspace_owner_usage_nudge": true,
	"tool_search_always_defer_mcp_tools": true, "remote_compaction_v2": true, "multi_agent_mode": true,
}

// codexConfigKeepsDaemon reports whether one configuration override keeps
// the TUI on the daemon (daemon_startup.rs config_exclusion): flag is -c,
// --config, --enable or --disable and value its argument. known is false
// for a form AMQ does not classify, such as a features table.
func codexConfigKeepsDaemon(flag, value string) (keeps, known bool) {
	if flag == "--enable" || flag == "--disable" {
		return codexDaemonFeatures[value], true
	}
	key, raw, ok := strings.Cut(value, "=")
	key = strings.TrimSpace(key)
	if !ok || key == "features" || key == "tui" {
		return false, false
	}
	feature, isFeature := strings.CutPrefix(key, "features.")
	allowed := key == "suppress_unstable_features_warning" || key == "tui.fullscreen_transcript" || isFeature && codexDaemonFeatures[feature]
	if !allowed {
		return false, true
	}
	// An allowed key keeps the daemon only with a boolean; AMQ reads only
	// the bare TOML spellings of one.
	raw = strings.TrimSpace(raw)
	return raw == "true" || raw == "false", raw == "true" || raw == "false"
}

// codexSubcommands are codex-cli 0.160's subcommands (codex --help, plus the
// hidden ones and aliases cli/src/main.rs accepts). As the
// first positional argument one is not a prompt and runs no ordinary TUI
// start, so AMQ cannot tell where it runs.
var codexSubcommands = map[string]bool{
	"agents": true, "exec": true, "e": true, "review": true, "login": true, "logout": true, "mcp": true,
	"plugin": true, "app-server": true, "remote-control": true, "app": true, "completion": true,
	"update": true, "doctor": true, "sandbox": true, "debug": true, "apply": true, "a": true,
	"resume": true, "queue": true, "archive": true, "delete": true, "migrate-rollouts": true, "migrate-nfs-db": true,
	"unarchive": true, "fork": true, "cloud": true, "cloud-tasks": true, "exec-server": true, "features": true,
	"help": true, "stdio-to-uds": true, "responses-api-proxy": true, "tcp-tunnel": true, "execpolicy": true,
}

// codexLaunchArgs classifies the recognized plain-TUI grammar independently
// of the environment and effective features. Backend uncertainty can still
// describe a TUI; unknown or incomplete argument grammar does not.
func codexLaunchArgs(args []string) (embedded, unknown, tui bool) {
	// The whole command line is read before deciding: --remote, an option
	// AMQ does not know, or an unclassified override outranks every reason
	// to call the TUI embedded.
	tui = true
	prompt := false
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			if remaining := len(args) - i - 1; remaining > 1 || prompt && remaining > 0 {
				tui = false
			}
			break // the rest is the prompt
		}
		if !strings.HasPrefix(args[i], "-") {
			if !prompt && codexSubcommands[args[i]] {
				return embedded, true, false
			}
			if prompt {
				tui = false // more than one positional prompt is not classified
			}
			prompt = true
			continue
		}
		flag, value, inline := strings.Cut(args[i], "=")
		switch {
		case (codexFlagOptions[flag] || codexEmbeddedFlags[flag]) && inline, !codexFlagOptions[flag] && !codexEmbeddedFlags[flag] && !codexValueOptions[flag]:
			return embedded, true, false
		case codexFlagOptions[flag]:
			continue
		case codexEmbeddedFlags[flag]:
			embedded = true
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				return embedded, true, false
			}
			i++
			value = args[i]
		}
		if value == "" || strings.HasPrefix(value, "-") {
			tui = false
		}
		if flag == "-p" || flag == "--profile" {
			embedded = true
			continue
		}
		if flag != "-c" && flag != "--config" && flag != "--enable" && flag != "--disable" {
			continue
		}
		feature := strings.TrimSpace(value)
		if flag == "-c" || flag == "--config" {
			key, _, _ := strings.Cut(value, "=")
			feature = strings.TrimPrefix(strings.TrimSpace(key), "features.")
		}
		keeps, known := codexConfigKeepsDaemon(flag, value)
		switch {
		case codexGatingFeatures[feature] || !known:
			unknown = true
			if !known {
				tui = false
			}
		case !keeps:
			embedded = true
		}
	}
	return embedded, unknown, tui
}

// codexAliasEmbedded uses only the invocation. A renamed executable can
// read a different home and reach a different daemon.
func codexAliasEmbedded(args []string) bool {
	embedded, unknown, tui := codexLaunchArgs(args)
	return tui && !unknown && (embedded || codexlaunch.EmbeddedEnvironment())
}

// codexLaunchBackend reports where a Codex TUI started with args in wd runs
// (codex-cli 0.160 tui/src/startup_orchestration.rs:176-540), with the
// effective features for its directory. A Codex that reports no
// daemon_auto_start feature predates the daemon and runs embedded; a
// failed feature probe establishes nothing.
func codexLaunchBackend(ctx context.Context, cmdName string, args []string, wd, codexHome string) (codexBackend, map[string]bool) {
	envEmbedded := codexlaunch.EmbeddedEnvironment()
	embedded, unknown, _ := codexLaunchArgs(args)
	if unknown {
		return codexBackendUnknown, nil
	}
	if embedded || envEmbedded {
		return codexEmbedded, nil
	}
	dir := codexLaunchDir(args, wd)
	features, err := codexEffectiveFeatures(ctx, cmdName, dir)
	if err != nil {
		return codexBackendUnknown, nil
	}
	if _, daemon := features["daemon_auto_start"]; !daemon {
		return codexEmbedded, features
	}
	// The Bedrock wizard can exclude a signed-out TUI from the daemon.
	// A successful login-status probe rules out that exclusion; a failed
	// probe cannot distinguish missing auth from an unreadable configuration.
	if features["bedrock_setup_wizard"] && !codexLoginConfigured(ctx, cmdName, wd, dir, codexHome) {
		return codexBackendUnknown, features
	}
	if _, err := codex.ControlSocket(codexHome); err != nil && !features["daemon_auto_start"] {
		return codexEmbedded, features
	}
	return codexOnDaemon, features
}

// codexLaunchDir is the directory a Codex TUI started with args in wd runs
// in: the last -C/--cd value resolved against wd, or wd. It reads -C DIR,
// the attached -CDIR, -C=DIR, --cd DIR and --cd=DIR.
func codexLaunchDir(args []string, wd string) string {
	dir := wd
	for i, arg := range args {
		if arg == "--" {
			break
		}
		flag, value, inline := strings.Cut(arg, "=")
		if len(arg) > 2 && strings.HasPrefix(arg, "-C") && arg[2] != '=' {
			flag, value, inline = "-C", arg[2:], true
		}
		if flag != "-C" && flag != "--cd" {
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				break
			}
			value = args[i+1]
		}
		dir = value
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(wd, dir)
		}
	}
	return filepath.Clean(dir)
}

// startCodexOnNamedDaemonThread names a Codex TUI that will run on the
// managed app-server daemon (codex-cli 0.160): it creates and names a thread
// on the daemon, then returns args that resume it (4ip). The rollout path
// cannot see a daemon thread, so done is false only for an embedded Codex,
// which the caller then names that way. Otherwise naming is settled here:
// the thread is named, or AMQ says once why it is not and args are the
// user's unchanged.
func startCodexOnNamedDaemonThread(cmdName string, agentArgs []string, name string, record func(thread string) error) (args []string, done bool) {
	if launch.ProviderForExecutable(cmdName) != launch.CodexProvider {
		// An alias can use the process-bound namer when the launch itself
		// selects an embedded TUI. Its daemon and home have no AMQ binding.
		if codexAliasEmbedded(agentArgs) {
			return nil, false
		}
		_ = writeStderr("%s\n", coopNamedTUIManualReminder(name, cmdName, "the alias has no verified embedded naming target"))
		return agentArgs, true
	}
	wd, err := os.Getwd()
	if err != nil {
		return nil, false
	}
	codexHome, err := codexHomeDir()
	if err != nil {
		return nil, false
	}
	discovery, cancelDiscovery := context.WithTimeout(context.Background(), codexDaemonNamingTimeout)
	backend, features := codexLaunchBackend(discovery, cmdName, agentArgs, wd, codexHome)
	cancelDiscovery()
	report := func(reason string) ([]string, bool) {
		_ = writeStderr("%s\n", coopNamedTUIManualReminder(name, cmdName, reason))
		// coop exec then gives the seat its identity through configuration
		// overrides, which make the TUI run its own app-server
		// (pinCodexShellIdentity); a --remote seat is refused there instead.
		if !codexArgsHaveRemote(agentArgs) {
			_ = writeStderr("this Codex seat runs off the shared daemon (%s), so amq-remote cannot attach to it\n", reason)
		}
		return agentArgs, true
	}
	switch backend {
	case codexEmbedded:
		return nil, false
	case codexBackendUnknown:
		return report("AMQ cannot tell whether this Codex runs on its shared daemon")
	}
	cwd, ok := codexDaemonThreadDir(agentArgs, wd)
	if !ok {
		return report("these Codex options cannot carry over to a thread AMQ names")
	}
	// thread/start records trust for a directory Codex has no decision for,
	// before the TUI asks the user. Only an already trusted directory is
	// started on the daemon.
	if !codexlaunch.TrustsDir(codexHome, cwd) {
		return report("Codex does not trust " + cwd + " yet")
	}
	// With terminal_visualization_instructions off the TUI's thread/resume
	// carries no developer instructions (tui/src/app_server_session.rs:
	// 2130-2132, terminal_visualization_instructions.rs:14-19), so the
	// model's instructions match a TUI start whether the daemon reloads the
	// thread or not. One setting differs, as for any `codex resume` of a
	// thread with no turns: a fresh TUI start forces model_reasoning_summary
	// to "none" unless the user set it, while a resume keeps the model
	// default.
	if features["terminal_visualization_instructions"] {
		return report("terminal_visualization_instructions is on")
	}
	sock, err := codex.ControlSocket(codexHome)
	if err != nil {
		// The TUI starts a daemon and runs on it. AMQ does not start it: `codex
		// app-server daemon start` replaces the daemon's saved feature
		// overrides (app-server-daemon/src/lib.rs:392, 405-438), which the
		// TUI's own start keeps.
		return report("no Codex daemon is running yet; this Codex starts one, so the next launch is named")
	}
	// Tool commands of a daemon thread run in the daemon's environment, not
	// the TUI's, so a thread is created only when its AMQ identity can be
	// recorded.
	if record == nil {
		return report("AMQ cannot record this session's identity for Codex tool commands")
	}
	ctx, cancel := context.WithTimeout(context.Background(), codexDaemonNamingTimeout)
	defer cancel()
	notice := time.AfterFunc(codexDaemonNamingNotice, func() {
		_ = writeStderr("naming %s on the Codex daemon; it is busy, this can take up to a minute\n", name)
	})
	id, err := codex.StartThread(ctx, sock, cwd, name, "", codex.ThreadSettings{})
	notice.Stop()
	if err != nil {
		return report("Codex daemon: " + err.Error())
	}
	// The resume arguments go back to coop exec, which records the
	// identity for this thread before exec and stops the launch if it
	// cannot (recordResumedCodexThread).
	_ = writeStderr("named %s\n", name)
	return append([]string{"resume", id}, agentArgs...), true
}

// codexEffectiveFeatures returns Codex's effective feature flags for dir as
// `codex features list` prints them: one "<name> <stage> <true|false>" row
// per feature, from the same layers the TUI loads (codex-cli 0.160
// cli/src/main.rs FeaturesSubcommand::List, cloud_config::load_config).
// The listing runs in dir within the caller's deadline.
func codexEffectiveFeatures(ctx context.Context, cmdName, dir string) (map[string]bool, error) {
	output, err := codexFeaturesListOutput(ctx, cmdName, dir)
	if err != nil {
		return nil, fmt.Errorf("codex features list: %w", err)
	}
	features := make(map[string]bool)
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		switch fields[len(fields)-1] {
		case "true":
			features[fields[0]] = true
		case "false":
			features[fields[0]] = false
		}
	}
	return features, nil
}

// codexDaemonOptions maps each option that keeps a Codex TUI on the managed
// daemon and takes effect on `codex resume <id>` as on a fresh start to its
// canonical name and the values Codex accepts (codex-cli 0.160: daemon
// exclusion in tui/src/daemon_startup.rs, resume merge in cli/src/main.rs,
// resume permissions and model overrides in tui/src/resume_permissions.rs and
// app/config_persistence.rs, value enums in utils/cli). nil values take any
// argument; a missing entry is a flag without one.
var codexDaemonOptions = map[string]struct {
	name   string
	values []string
	arg    bool
}{
	"-m": {name: "model", arg: true}, "--model": {name: "model", arg: true},
	"-a": {name: "approval", arg: true, values: []string{"on-request", "never"}}, "--ask-for-approval": {name: "approval", arg: true, values: []string{"on-request", "never"}},
	"-s": {name: "sandbox", arg: true, values: []string{"read-only", "workspace-write", "danger-full-access"}}, "--sandbox": {name: "sandbox", arg: true, values: []string{"read-only", "workspace-write", "danger-full-access"}},
	"-C": {name: "cd", arg: true}, "--cd": {name: "cd", arg: true},
	"--add-dir":       {name: "add-dir", arg: true},
	"--no-alt-screen": {name: "no-alt-screen"},
	"--yolo":          {name: "yolo"}, "--dangerously-bypass-approvals-and-sandbox": {name: "yolo"},
}

// codexDaemonThreadDir reports whether a Codex TUI on the managed daemon
// takes every option in args on `codex resume <id>` as it would on a fresh
// start, and returns the thread
// directory: the -C/--cd directory resolved against wd, or wd. Only options
// in codexDaemonOptions qualify, each once (--add-dir may repeat), with a
// value Codex accepts, and --yolo never with an approval policy, so Codex
// refuses no launch that AMQ already started a thread for. Others are
// refused by resume (--worktree) or were not checked.
func codexDaemonThreadDir(args []string, wd string) (string, bool) {
	dir := wd
	seen := make(map[string]bool)
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		option, ok := codexDaemonOptions[flag]
		if !ok || inline && !option.arg || seen[option.name] && option.name != "add-dir" {
			return "", false
		}
		seen[option.name] = true
		if !option.arg {
			continue
		}
		if !inline {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", false
			}
			i++
			value = args[i]
		}
		if value == "" || option.values != nil && !slices.Contains(option.values, value) {
			return "", false
		}
		if option.name == "cd" {
			dir = value
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(wd, dir)
			}
		}
	}
	if seen["yolo"] && seen["approval"] {
		return "", false
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", false
	}
	return filepath.Clean(dir), true
}

func coopNamedUnknownReminder(me, binary string) string {
	return fmt.Sprintf(
		"amq coop exec --named: name this CLI session %q manually (unknown binary %q)",
		me,
		filepath.Base(binary),
	)
}

// applyCoopNamedBeforeExecAt returns the arguments that name the session
// and, for a CLI named through its terminal, the start of that namer. The
// caller starts it only after the startup marker decision is published, so
// the namer, like the doorbell, never types before it can see the marker.
func applyCoopNamedBeforeExecAt(
	named coopNamedChoice,
	cmdName string,
	facts harness.Facts,
	agentArgs []string,
	name string,
	execStart time.Time,
	record func(thread string) error,
) ([]string, func(root, handle, createdChatID string), error) {
	if !named.enabled {
		return agentArgs, nil, nil
	}
	if agentArgsPreventAutoName(facts, agentArgs) {
		return agentArgs, nil, nil
	}
	switch facts.Naming {
	case harness.NamingArgv:
		return append([]string{"--name", name}, agentArgs...), nil, nil
	case harness.NamingTUI:
		if facts.Name == harness.Codex && !named.daemonless {
			if args, done := startCodexOnNamedDaemonThread(cmdName, agentArgs, name, record); done {
				return args, nil, nil
			}
		}
		return agentArgs, func(root, handle, createdChatID string) {
			if err := startCoopNamedTUIInjector(name, cmdName, facts.Name, root, handle, execStart, createdChatID); err != nil {
				_ = writeStderr("warning: coop named inject: %v\n", err)
			}
		}, nil
	case harness.NamingUnknown:
		// Default naming is best effort: an unknown CLI starts quietly. Only
		// an explicit request is owed the manual step (7ja).
		if named.explicit {
			_ = writeStderr("%s\n", coopNamedUnknownReminder(name, cmdName))
		}
		return agentArgs, nil, nil
	default:
		return agentArgs, nil, nil
	}
}
