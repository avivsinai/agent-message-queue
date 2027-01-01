//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

const wakeReadyTimeout = 25 * time.Second

const wakeProcessExitTimeout = 5 * time.Second

func killWakeHelperProcessWithHandle(proc *os.Process) error { return killWakeProcess(proc) }

var coopExecProcess = syscall.Exec

func openCoopWakeTTY() (*os.File, error) {
	return os.OpenFile("/dev/tty", os.O_WRONLY|unix.O_CLOEXEC, 0)
}

func openCoopWakeAttention(output *os.File) (*os.File, error) {
	if attention, err := openCoopWakeTTY(); err == nil {
		return attention, nil
	}
	if output == nil {
		return nil, fmt.Errorf("wake diagnostics are unavailable")
	}
	fd, err := unix.Dup(int(output.Fd()))
	if err != nil {
		return nil, fmt.Errorf("duplicate wake diagnostics for non-terminal attention: %w", err)
	}
	unix.CloseOnExec(fd)
	attention := os.NewFile(uintptr(fd), output.Name())
	if attention == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("adopt non-terminal wake attention descriptor")
	}
	return attention, nil
}

// coopExecRun is the state of one coop exec invocation, shared by its phases.
type coopExecRun struct {
	managedLaunchNonce      string
	nativeLaunch            *claudeNativeLaunch
	fs                      *flag.FlagSet
	rootFlag                *string
	sessionFlag             *string
	meFlag                  *string
	roleFlag                *string
	noInitFlag              *bool
	noGitignoreFlag         *bool
	noWakeFlag              *bool
	requireWakeFlag         *bool
	wakeInjectModeFlag      *string
	wakeInjectViaFlag       *string
	wakeInjectArgFlags      multiStringFlag
	managedNoWakeReasonFlag *string
	yesFlag                 *bool
	namedFlag               *bool
	agentArgs               []string
	named                   coopNamedChoice
	cmdName                 string
	wakeInjectVia           string
	wakeInjectMode          string
	executionOptions        *launch.PrepareExecutionOptions
	agentHandle             string
	managedGuard            *managedExecutionGuard
	rootRequested           bool
	selectorFree            bool
	defaultSession          string
	warnedCreation          bool
	bootstrapBase           string
	root                    string
	sessionProvisioned      bool
	binaryPath              string
	creationDeprecated      bool
	baseEnv                 []string
	earlyOwner              *wakeOwner
	wakeProc                *os.Process
	wakeWaiter              *wakeProcessWaiter
	wakeChildCapability     *authoritativeWakeChildCapability
	wakeHelperClaim         *retainedCoopWakeHelperClaim
	wakeHelperClaimErr      error
	cleanupWakeReady        func()
	retainWakeHelperClaim   func()
	cleanupWakeHelper       func(preservePersistedClaim bool) error
	// wakeOwned is true once this launch's wake is ready and its claim is
	// validated as this process's. wakeReused names an already-running wake
	// that cannot receive this launch's startup-hold pipe.
	wakeOwned      bool
	wakeReused     bool
	wakeMarkerOnly bool
	// wakeStartupHold is the parent end of the wake's startup hold; closing
	// it lets the wake admit input.
	wakeStartupHold *os.File
	// managedProvider is the managed launch ticket's provider: the harness
	// a wrapped seat runs behind its wrapper executable.
	managedProvider       string
	managedCodexDaemon    bool
	managedTicketVerified bool
	// invocation identifies the worker. terminalFacts describes the outer program.
	invocation    harness.Invocation
	terminalFacts harness.Facts
	// rootID is the identity token of the directory whose mailbox
	// provisionRoot proved, read from that opened directory, never from a
	// later lookup of the path; "" (unreadable) matches no directory. The
	// identity record is written only into that directory.
	rootID string
}

func runCoopExec(args []string) error {
	c := &coopExecRun{}
	amqArgs, usage := c.defineFlags(args)

	if handled, err := parseFlagsAllowPositionals(c.fs, amqArgs, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	var err error
	var managedTicket *launch.ExecutionTicket
	if err := c.validateFlags(); err != nil {
		return err
	}

	// Derive agent handle from command basename (or --me override).
	c.agentHandle = *c.meFlag
	if c.agentHandle == "" {
		c.agentHandle = strings.ToLower(filepath.Base(c.cmdName))
	}
	c.agentHandle, err = normalizeHandle(c.agentHandle)
	if err != nil {
		return fmt.Errorf("cannot derive agent handle from %q: %w (use --me to override)", c.cmdName, err)
	}
	if c.managedLaunchNonce != "" {
		c.managedGuard, err = acquireManagedExecutionGuard(*c.rootFlag, c.agentHandle, c.managedLaunchNonce, c.executionOptions)
		if err != nil {
			return ActionRequiredError("refusing managed execution options before root mutation: %v", err)
		}
		defer func() { _ = c.managedGuard.Close() }()
		if ticket, ticketErr := launch.LoadExecutionTicket(c.managedGuard.root, c.agentHandle); ticketErr == nil && ticket.LaunchNonce == c.managedLaunchNonce {
			c.managedProvider = ticket.Provider
			c.managedCodexDaemon = ticket.Provider == launch.CodexProvider && ticket.PreSpawnAcquire
			c.managedTicketVerified = true
			c.invocation = managedInvocation(ticket)
			managedTicket = &ticket
			if flagWasVisited(c.fs, "role") && ticket.Launch != nil && ticket.Launch.Role != "" && ticket.Launch.Role != *c.roleFlag {
				return UsageError("--role %q conflicts with managed launch role %q", *c.roleFlag, ticket.Launch.Role)
			}
		}
	}
	if err := refuseManagedNameFlagOnWrapperArgs(c, managedTicket); err != nil {
		return err
	}

	if c.wakeInjectMode == wakeInjectModeClaudeNative {
		c.nativeLaunch, err = prepareClaudeNativeLaunch(managedTicket)
		if err != nil {
			return ActionRequiredError("%v", err)
		}
	}
	if err := c.selectRoot(); err != nil {
		return err
	}
	if err := c.classifyHarness(); err != nil {
		return err
	}
	if flagWasVisited(c.fs, "role") {
		if c.invocation.Launch == nil {
			c.invocation.Launch = &agentidentity.LaunchFacts{}
		}
		c.invocation.Launch.Role = *c.roleFlag
	}

	if err := managedCodexDumbTerminalRefusal(managedTicket); err != nil {
		return err
	}
	if facts, _ := harness.ForExecutable(c.cmdName); c.managedLaunchNonce == "" && facts.Name == harness.Codex {
		_, _, tui := codexLaunchArgs(c.agentArgs)
		if err := codexDumbTerminalRefusal(c.agentArgs, os.LookupEnv); err != nil {
			return err
		}
		if tui {
			var missing []string
			if !term.IsTerminal(int(os.Stdin.Fd())) {
				missing = append(missing, "stdin")
			}
			if !term.IsTerminal(int(os.Stdout.Fd())) {
				missing = append(missing, "stdout")
			}
			if len(missing) > 0 {
				return UsageError("interactive Codex requires terminal stdin and stdout (missing: %s)", strings.Join(missing, " and "))
			}
		}
	}
	if flagWasVisited(c.fs, "role") && c.root != "" {
		roleRoot := c.root
		if c.selectorFree {
			roleRoot = filepath.Join(roleRoot, c.defaultSession)
		}
		if err := checkCoopExecRoleConflict(roleRoot, c.agentHandle, *c.roleFlag); err != nil {
			return err
		}
	}
	command, selected := c.cmdName, c.binaryPath
	if managedTicket != nil {
		index := 0
		if managedTicket.Wrapper != nil {
			index = len(managedTicket.Wrapper.Args) + 1
		}
		if index < len(managedTicket.TargetArgv) {
			command, selected = managedTicket.TargetArgv[index], managedTicket.ProviderExecutable
		}
	}
	warnShadowedHarness(command, selected, managedTicket)
	admission, err := admitZapGate(c.root)
	if err != nil {
		return err
	}
	err = c.provisionRoot()
	admission.Release()
	if err != nil {
		return err
	}
	if !*c.noWakeFlag {
		if err := prepareCoopWakeLock(
			c.root,
			c.agentHandle,
			*c.yesFlag,
			coopWakeRemedyForCommand(c.root, c.agentHandle, c.cmdName, c.agentArgs),
		); err != nil {
			return err
		}
	}

	// Start amq wake in background (unless --no-wake). Every coop-started wake
	// is bound to this exact process identity and exits when the exec-replaced
	// agent exits. On failed Exec, stable child cleanup stops it immediately.
	c.baseEnv = unsetEnvVar(
		unsetEnvVar(
			unsetEnvVar(
				unsetEnvVar(
					unsetEnvVar(os.Environ(), launch.InternalLaunchNonceEnv),
					envWakeOwner,
				),
				envWakePrivateStopFD,
			),
			envWakeAttentionFD,
		),
		envSeatHostOwner,
	)
	c.retainWakeHelperClaim = func() {
		retained, err := captureRetainedCoopWakeHelperClaim(c.wakeProc, c.root, c.agentHandle)
		if err != nil {
			c.wakeHelperClaimErr = errors.Join(c.wakeHelperClaimErr, err)
			return
		}
		if retained != nil {
			if c.wakeHelperClaim != nil {
				_ = c.wakeHelperClaim.Close()
			}
			c.wakeHelperClaim = retained
		}
	}
	c.cleanupWakeHelper = func(preservePersistedClaim bool) error {
		cleanupErr := cleanupCoopWakeStartupHelper(
			c.wakeProc,
			c.wakeWaiter,
			c.wakeChildCapability,
			c.earlyOwner,
			c.root,
			c.agentHandle,
			preservePersistedClaim,
			c.wakeHelperClaim,
		)
		c.wakeHelperClaim = nil
		return errors.Join(cleanupErr, c.wakeHelperClaimErr)
	}
	if !*c.noWakeFlag {
		amqExecutable, binErr := os.Executable()
		if binErr != nil {
			return fmt.Errorf("resolve current amq executable: %w", binErr)
		}
		amqBin, binErr := coopWakeExecutionPath(amqExecutable)
		if binErr != nil {
			return binErr
		}
		wakeLaunchLocator := coopWakeLaunchLocator(os.Args[0])

		captured, ownerErr := captureAuthoritativeCurrentWakeOwner()
		if ownerErr != nil {
			return fmt.Errorf("capture exact coop wake owner: %w", ownerErr)
		}
		c.earlyOwner = &captured
		readyPath, cleanupReady, readyErr := newWakeReadyFile()
		if readyErr != nil {
			inspection := inspectWakeLock(c.root, c.agentHandle)
			if err := handleCoopWakeSetupFailure(*c.requireWakeFlag, inspection, "create wake readiness file", c.agentHandle, readyErr); err != nil {
				return err
			}
		} else {
			c.cleanupWakeReady = cleanupReady
			defer cleanupReady()
			wakeCmd := exec.Command(amqBin, buildCoopWakeArgs(c.agentHandle, c.root, coopWakeInjectMode(c.wakeInjectMode, coopWakeHarness(c.terminalFacts, c.managedProvider)), coopWakeHarness(c.terminalFacts, c.managedProvider), c.wakeInjectVia, []string(c.wakeInjectArgFlags), readyPath)...)
			if wakeLaunchLocator != "" {
				// Execute the already-running image, but preserve the absolute,
				// unresolved invocation locator as argv[0] so the child can safely
				// validate and observe installer symlink flips without a launch TOCTOU.
				wakeCmd.Args[0] = wakeLaunchLocator
			}
			// Set AM_ROOT in wake's env so the helper process resolves the same
			// session root even if the parent shell inherited a different value.
			wakeEnv, wakeEnvErr := wakeCommandEnv(c.baseEnv, c.root, c.earlyOwner)
			if wakeEnvErr != nil {
				return wakeEnvErr
			}
			wakeEnv = unsetEnvVar(wakeEnv, envClaudeNativeLaunch)
			if c.nativeLaunch != nil {
				encoded, err := json.Marshal(c.nativeLaunch)
				if err != nil {
					return err
				}
				wakeEnv = setEnvVar(wakeEnv, envClaudeNativeLaunch, string(encoded))
			}
			wakeEnv = unsetEnvVar(wakeEnv, envPiConfirmationNonce)
			if managedTicket != nil && managedTicket.PiAlias() != "" {
				wakeEnv = setEnvVar(wakeEnv, envPiConfirmationNonce, managedTicket.LaunchNonce)
			}
			wakeCmd.Env = wakeEnv
			wakeCmd.Stdin = os.Stdin
			wakeOutput, outputErr := openCoopWakeOutput(c.root, c.agentHandle)
			if outputErr != nil {
				return fmt.Errorf("open durable coop wake diagnostics: %w", outputErr)
			}
			defer func() { _ = wakeOutput.Close() }()
			wakeAttention, attentionErr := openCoopWakeAttention(wakeOutput)
			if attentionErr != nil {
				return fmt.Errorf("open isolated coop wake attention: %w", attentionErr)
			}
			defer func() { _ = wakeAttention.Close() }()
			wakeCmd.Stdout = wakeOutput
			wakeCmd.Stderr = wakeOutput
			if err := attachWakeAttentionFD(wakeCmd, wakeAttention); err != nil {
				return fmt.Errorf("attach isolated coop wake attention: %w", err)
			}
			hold, childEnd, err := attachWakeStartupHold(wakeCmd)
			if err != nil {
				return fmt.Errorf("attach coop wake startup hold: %w", err)
			}
			c.wakeStartupHold = hold
			defer func() { _ = hold.Close() }()
			err = c.superviseWakeHelper(wakeCmd, readyPath)
			_ = childEnd.Close()
			if err != nil {
				return err
			}
		}
	}
	if c.managedGuard != nil {
		if err := c.managedGuard.Close(); err != nil {
			return ActionRequiredError("release managed execution option guard after wake startup: %v", err)
		}
	}
	return c.execAgent()
}

// defineFlags registers the coop exec flags on c.fs, splitting the
// agent's own flags at "--". It returns the AMQ arguments and the usage.
func (c *coopExecRun) defineFlags(args []string) ([]string, func()) {
	c.managedLaunchNonce = strings.TrimSpace(os.Getenv(launch.InternalLaunchNonceEnv))
	// Split at "--" before flag parsing so agent flags aren't consumed.
	var amqArgs []string
	amqArgs, c.agentArgs = splitDashDash(args)

	c.fs = flag.NewFlagSet("coop exec", flag.ContinueOnError)
	c.rootFlag = c.fs.String("root", "", "Root directory (override auto-detection)")
	c.sessionFlag = c.fs.String("session", "", "Session name (shorthand for --root .agent-mail/<name>)")
	c.meFlag = c.fs.String("me", "", "Agent handle (override auto-derivation from command name)")
	c.roleFlag = c.fs.String("role", "", "Declared role to record in the agent identity")
	c.noInitFlag = c.fs.Bool("no-init", false, "Don't auto-initialize if .amqrc is missing")
	c.noGitignoreFlag = c.fs.Bool("no-gitignore", false, "When auto-initializing, do not modify .gitignore")
	c.noWakeFlag = c.fs.Bool("no-wake", false, "Don't start amq wake in background")
	c.requireWakeFlag = c.fs.Bool("require-wake", false, "Fail if amq wake cannot start and acquire its lock")
	c.wakeInjectModeFlag = c.fs.String("wake-inject-mode", wakeInjectModeAuto, "Wake injection mode: auto, raw, paste, none, claude-native")
	c.wakeInjectViaFlag = c.fs.String("wake-inject-via", "", "Start wake with this absolute --inject-via executable, enabling later amq wake repair")
	c.fs.Var(&c.wakeInjectArgFlags, "wake-inject-arg", "Fixed argument for wake --inject-via before the payload (repeatable)")
	c.managedNoWakeReasonFlag = c.fs.String("managed-no-wake-reason", "", "")
	c.yesFlag = c.fs.Bool("y", false, "Skip confirmation prompts (including clearing a blocking wake)")
	c.namedFlag = c.fs.Bool("named", true, "Stamp the session and AM_ME onto the spawned CLI session name")

	usage := usageWithFlags(c.fs, "amq coop exec [options] <command> [-- <command-flags>]",
		"Set up co-op mode and exec into the agent (usually replaces this process).",
		"",
		"Sets AM_ROOT to the selected base or session root, and AM_ME,",
		"starts amq wake in background, then",
		"replaces itself with the given command via exec.",
		"When stdin is a terminal and this launch owns the agent's wake (not",
		"with --no-wake or a managed launch), Grok, and agy with",
		"AGY_CLI_OSC7501=on, run behind a terminal relay instead: coop exec",
		"stays as their terminal and reads their prompt status, so the",
		"doorbell waits while a prompt is open. Grok needs stdout and stderr",
		"to be terminals too; otherwise it starts directly.",
		"",
		"If neither --session nor --root is given, defaults to the declared",
		"default_session from .amq/launch.json, or collab when none is declared.",
		"The agent handle is derived from the command basename unless --me is set.",
		"--role records the seat's declared role in its identity. Omitting --role keeps a recorded role. A different role that is already recorded is refused. For a seat started by amq launch, a later plain coop exec keeps the role but drops the launch cwd and model.",
		"",
		"Examples:",
		"  amq coop exec claude                              # Exec into Claude Code (declared session or collab)",
		"  amq coop exec codex -- --dangerously-bypass-approvals-and-sandbox  # Codex with flags",
		"  amq coop exec grok                                # Grok CLI, caller flags forwarded as-is",
		"  amq coop exec agy                                 # Antigravity CLI, caller flags forwarded as-is",
		"  amq coop exec --session feature-x claude          # Isolated session",
		"  amq coop exec --root .agent-mail/auth claude      # Explicit root (no session default)",
		"  amq coop exec --require-wake --wake-inject-mode none claude  # Zero-input wake",
		"  amq coop exec --wake-inject-via /path/to/injector codex",
		"  amq coop exec --me myagent bash                   # Debug shell with AMQ env",
		"  amq coop exec --named=false claude              # Disable automatic session naming",
		"",
		"Wake readiness:",
		"  Coop never reuses a generic wake because it has no persisted",
		"  exact-owner identity. Only an exact owner-bound inject-via wake can be",
		"  reused; stop an older generic wake before retrying coop exec.",
	)
	return amqArgs, usage
}

// refuseManagedNameFlagOnWrapperArgs keeps the managed-launch --named refusal
// on the provider's own arguments. A wrapper contract allows any static args,
// so the wrapper's own -- (separator) or -n (value flag) never counts: the
// scan reads only the provider argv the ticket stores after the wrapper
// prefix, never the joined command line, where those args hide or shift the
// scan.
func refuseManagedNameFlagOnWrapperArgs(c *coopExecRun, ticket *launch.ExecutionTicket) error {
	if c.managedLaunchNonce == "" || !flagWasVisited(c.fs, "named") || !*c.namedFlag {
		return nil
	}
	// Ticket-backed naming needs no provider --name: the managed wrapper
	// starts the naming sidecar for codex from the prepared ticket. Only a
	// ticket loaded under the managed execution guard, matching the launch
	// nonce and carrying Named, authenticates this; a bare --named without
	// that ticket keeps the refusal.
	if ticket != nil && ticket.Provider == launch.CodexProvider &&
		ticket.Execution != nil && ticket.Execution.Named {
		return nil
	}
	providerArgs := c.agentArgs
	if ticket != nil && ticket.Wrapper != nil {
		prefix := len(ticket.Wrapper.Args) + 1
		if prefix >= len(ticket.TargetArgv) {
			return UsageError("--named is not supported under a managed launch; declare the name in the launch plan instead")
		}
		providerArgs = ticket.TargetArgv[prefix+1:]
	}
	if !launch.ArgsHaveNameFlag(providerArgs) {
		return UsageError("--named is not supported under a managed launch; declare the name in the launch plan instead")
	}
	return nil
}

// validateFlags checks the parsed flags and derives the command, the
// session naming choice, the wake injector and managed execution options.
func (c *coopExecRun) validateFlags() error {
	var err error
	if flagWasVisited(c.fs, "role") {
		if *c.roleFlag == "" {
			return UsageError("--role must not be blank")
		}
		if err := (&agentidentity.LaunchFacts{Role: *c.roleFlag}).Validate(); err != nil {
			return UsageError("--role: %v", err)
		}
	}
	c.named, err = resolveCoopNamedEnabled(flagWasVisited(c.fs, "named"), *c.namedFlag)
	if err != nil {
		return err
	}
	if c.managedLaunchNonce != "" {
		// Managed launches use the ticket's exact provider argv for naming.
		c.named.enabled = false
	}
	remaining := c.fs.Args()
	if len(remaining) == 0 {
		return UsageError("command required (e.g., 'claude', 'codex', 'bash')")
	}
	c.cmdName = remaining[0]
	// Extra positional args before "--" are appended to agent args.
	if len(remaining) > 1 {
		c.agentArgs = append(remaining[1:], c.agentArgs...)
	}
	// Before any root, wake or naming work. A managed plan's arguments
	// passed the launch grammar, which admits no caller --remote and no
	// identity override; only a daemon seat's own template names --remote.
	if c.managedLaunchNonce == "" {
		if err := refuseCodexSeatArgs(c.cmdName, c.agentArgs); err != nil {
			return err
		}
	}
	if err := refuseCodexIncludePolicy(c.cmdName); err != nil {
		return err
	}
	if c.managedLaunchNonce != "" {
		if !flagWasVisited(c.fs, "root") || strings.TrimSpace(*c.rootFlag) == "" || !filepath.IsAbs(*c.rootFlag) {
			return ActionRequiredError("managed launch requires one explicit absolute --root")
		}
		if *c.sessionFlag != "" {
			return ActionRequiredError("managed launch forbids --session; use the ticket-bound exact --root")
		}
	}
	if *c.noWakeFlag && *c.requireWakeFlag {
		return UsageError("--require-wake cannot be used with --no-wake")
	}
	declaredWakeInjectVia := strings.TrimSpace(*c.wakeInjectViaFlag)
	c.wakeInjectVia = declaredWakeInjectVia
	c.wakeInjectMode, err = normalizeWakeInjectMode(*c.wakeInjectModeFlag)
	if err != nil {
		return UsageError("--wake-inject-mode: %v", err)
	}
	if c.wakeInjectMode == wakeInjectModeClaudeNative &&
		(c.managedLaunchNonce == "" || *c.noWakeFlag || !*c.requireWakeFlag || c.wakeInjectVia != "" || len(c.wakeInjectArgFlags) != 0) {
		return UsageError("claude-native requires a fresh managed launch with --require-wake and no external injector")
	}
	if *c.wakeInjectViaFlag != "" && c.wakeInjectVia == "" {
		return UsageError("--wake-inject-via must not be blank")
	}
	if c.wakeInjectMode == wakeInjectModeNone && c.wakeInjectVia != "" {
		return UsageError("--wake-inject-via cannot be used with --wake-inject-mode none")
	}
	if c.wakeInjectMode == wakeInjectModeNone && len(c.wakeInjectArgFlags) > 0 {
		return UsageError("--wake-inject-arg cannot be used with --wake-inject-mode none")
	}
	if c.wakeInjectVia == "" && len(c.wakeInjectArgFlags) > 0 {
		return UsageError("--wake-inject-arg requires --wake-inject-via")
	}
	if c.wakeInjectVia != "" {
		resolvedWakeInjectVia, err := validateWakeInjectViaPath(c.wakeInjectVia)
		if err != nil {
			return UsageError("--wake-inject-via: %v", err)
		}
		c.wakeInjectVia = resolvedWakeInjectVia
	}
	managedOnlyOptions := flagWasVisited(c.fs, "managed-no-wake-reason")
	if managedOnlyOptions && c.managedLaunchNonce == "" {
		return UsageError("managed execution options require a trusted launch ticket")
	}
	if c.managedLaunchNonce != "" && (managedOnlyOptions || flagWasVisited(c.fs, "named") ||
		flagWasVisited(c.fs, "no-gitignore") || flagWasVisited(c.fs, "no-wake") ||
		flagWasVisited(c.fs, "require-wake") || flagWasVisited(c.fs, "wake-inject-mode") ||
		flagWasVisited(c.fs, "wake-inject-via") || flagWasVisited(c.fs, "wake-inject-arg")) {
		wakeMode := "enabled"
		if *c.noWakeFlag {
			wakeMode = "disabled"
		}
		managedInjectorMode := ""
		if flagWasVisited(c.fs, "wake-inject-mode") {
			managedInjectorMode = c.wakeInjectMode
		}
		options := launch.PrepareExecutionOptions{
			RequireWake:  *c.requireWakeFlag,
			NoGitignore:  *c.noGitignoreFlag,
			Named:        flagWasVisited(c.fs, "named") && *c.namedFlag,
			WakeMode:     wakeMode,
			AuditReason:  *c.managedNoWakeReasonFlag,
			InjectorMode: managedInjectorMode,
			InjectorVia:  declaredWakeInjectVia,
			InjectorArgs: append([]string(nil), c.wakeInjectArgFlags...),
		}
		if err := validateManagedExecutionOptions(options); err != nil {
			return UsageError("managed execution options: %v", err)
		}
		c.executionOptions = &options
	}
	return nil
}

// selectRoot resolves the session selector and the root, finds the agent
// command, and reads the declared default session, all before the first
// provisioning mutation.
func (c *coopExecRun) selectRoot() error {
	var err error
	c.rootRequested = flagWasVisited(c.fs, "root")
	sessionRequested := *c.sessionFlag != ""
	c.selectorFree = !c.rootRequested && !sessionRequested
	c.defaultSession = defaultSessionName

	// Resolve explicit --session (pure sugar for --root <base>/<session>).
	// A fresh Git worktree has no base yet; remember that bootstrap is needed
	// and provision the requested session after full coop init completes.
	c.bootstrapBase = ""
	if *c.sessionFlag != "" {
		if flagWasVisited(c.fs, "root") {
			return UsageError("--session and --root are mutually exclusive")
		}
		if err := validateSessionName(*c.sessionFlag); err != nil {
			return err
		}
		base, ambient, err := resolveCoopAmbientSessionBase()
		if err != nil {
			return err
		}
		if !ambient {
			if *c.noInitFlag {
				base, err = resolveBaseRoot()
				if err != nil {
					return err
				}
			} else {
				var found bool
				base, found, err = resolveDiscoveredBaseRootForBootstrap()
				if err != nil {
					return err
				}
				if !found {
					c.bootstrapBase = base
					base = ""
				}
			}
			base = teamProjectBase(base)
		}
		if base != "" {
			*c.rootFlag = filepath.Join(base, *c.sessionFlag)
		}
	}

	// Resolve root: --root flag (or --session-derived) > ambient context >
	// project/repo-local/global discovery > local initialization.
	c.root = *c.rootFlag
	c.sessionProvisioned = false
	if c.root == "" {
		ambientBase, ambient, ambientErr := resolveCoopAmbientSessionBase()
		if ambientErr != nil {
			return ambientErr
		}
		if ambient {
			c.root = ambientBase
		} else {
			var discoveredBase string
			var found bool
			var discoveryErr error
			if *c.noInitFlag {
				discoveredBase, found, discoveryErr = resolveDiscoveredBaseRoot()
			} else {
				discoveredBase, found, discoveryErr = resolveDiscoveredBaseRootForBootstrap()
			}
			if discoveryErr != nil {
				return discoveryErr
			}
			if found {
				c.root = teamProjectBase(discoveredBase)
			} else if discoveredBase != "" {
				c.bootstrapBase = discoveredBase
			}
		}
	}

	// Resolve the command binary after every pure flag/name validation but
	// before the first provisioning mutation: a typo'd command must fail
	// without minting roots, sessions, or mailboxes, while usage errors keep
	// their established precedence over command-not-found.
	c.binaryPath, err = exec.LookPath(c.cmdName)
	if err != nil {
		return fmt.Errorf("command not found: %s", c.cmdName)
	}

	if c.selectorFree {
		c.defaultSession, err = declaredCoopExecSession()
		if err != nil {
			return err
		}
	}
	c.creationDeprecated, err = hasBootstrapSuppressingDeclaration()
	if err != nil {
		return err
	}
	return nil
}

// classifyHarness fixes the observation and terminal facts for this launch.
func (c *coopExecRun) classifyHarness() error {
	c.terminalFacts, _ = harness.ForExecutable(c.binaryPath)
	if c.invocation.Harness == "" {
		c.invocation = harness.ResolveInvocation(c.binaryPath, c.agentArgs)
	}
	if c.managedLaunchNonce != "" {
		return nil
	}
	base := filepath.Base(c.binaryPath)
	key, err := harness.AliasKey(base)
	if err != nil {
		// No valid declaration can change this launch.
		return nil
	}
	aliases, err := harness.UserAliases()
	if err != nil {
		return WithExitCode(ExitUsage, err)
	}
	if target, ok := aliases[key]; ok {
		c.terminalFacts = harness.Lookup(target)
		c.invocation = harness.Invocation{Harness: target, UserAlias: base}
		return writeStderr("%s runs as harness %s (user alias)\n", base, target)
	}
	return nil
}

// provisionRoot creates the session or root when needed, pins the root to
// an absolute path, and ensures the agent mailbox inside a proven queue.
func (c *coopExecRun) provisionRoot() error {
	var err error
	// Explicit named sessions use the same direct-child creation boundary as
	// coop init/default exec. In particular, never let MkdirAll traverse a
	// pre-existing session symlink.
	if *c.sessionFlag != "" && c.root != "" {
		if *c.noInitFlag && !dirExists(c.root) {
			return fmt.Errorf("root %q does not exist; run 'amq coop init' first or remove --no-init", c.root)
		}
		base := filepath.Dir(c.root)
		if !dirExists(base) {
			if err := fsq.EnsureRootDirs(base); err != nil {
				return fmt.Errorf("failed to create base root %q: %w", base, err)
			}
		}
		requestedRoot := c.root
		if !dirExists(requestedRoot) {
			warnCoopExecCreationDeprecated(&c.warnedCreation)
		}
		c.root, c.rootID, err = provisionCoopExecSession(base, *c.sessionFlag, []string{c.agentHandle}, c.agentHandle, c.cmdName)
		if err != nil {
			return fmt.Errorf("failed to create session root %q: %w", requestedRoot, err)
		}
		c.sessionProvisioned = true
	}

	// Auto-init if needed (before session defaulting so full init fires on fresh projects).
	if c.root == "" || !dirExists(c.root) {
		if *c.noInitFlag {
			if c.root == "" {
				return fmt.Errorf("no project, repo-local, or global AMQ root found and no --root specified; run 'amq coop init' first or remove --no-init")
			}
			return fmt.Errorf("root %q does not exist; run 'amq coop init' first or remove --no-init", c.root)
		}

		if c.root != "" {
			// We have a root (from --root, --session, or .amqrc) — create root + agent dirs.
			if c.rootRequested {
				warnCoopExecCreationDeprecated(&c.warnedCreation)
			}
			delivery, err := fsq.CreateDirectoryPathExclusive(c.root)
			if err != nil {
				return fmt.Errorf("failed to create root %q: %w", c.root, err)
			}
			if err := delivery.EnsureRootDirs(); err != nil {
				_ = delivery.Close()
				return fmt.Errorf("failed to create root %q: %w", c.root, err)
			}
			if err := delivery.EnsureAgentDirs(c.agentHandle); err != nil {
				_ = delivery.Close()
				return fmt.Errorf("failed to create mailbox for %s at %q: %w", c.agentHandle, c.root, err)
			}
			_ = delivery.Close()
		} else {
			// No explicit, ambient, project, repo-local, or global root: run
			// full coop init. In a Git worktree, coop init relocates this to
			// the worktree top so nested invocations do not scatter queues.
			if !*c.yesFlag {
				location := "current directory"
				if c.bootstrapBase != "" {
					location = fmt.Sprintf("Git worktree at %s", filepath.Dir(c.bootstrapBase))
				}
				ok, err := confirmPromptYes(fmt.Sprintf("No project, repo-local, or global AMQ root found. Initialize co-op mode in %s?", location))
				if err != nil {
					return err
				}
				if !ok {
					return fmt.Errorf("initialization cancelled (not confirmed); pass -y to initialize without a prompt, or run `amq coop init` first")
				}
			}

			var initArgs []string
			if *c.noGitignoreFlag {
				initArgs = []string{"--no-gitignore"}
			}
			if err := runCoopInitInternal(initArgs, false); err != nil {
				return fmt.Errorf("init failed: %w", err)
			}

			// Reload root after init.
			existing, existingErr := findAndLoadAmqrc()
			if existingErr != nil {
				return fmt.Errorf("failed to load .amqrc after init: %w", existingErr)
			}
			c.root = existing.Config.Root
			if c.root != "" && !filepath.IsAbs(c.root) {
				c.root = filepath.Join(existing.Dir, c.root)
			}
		}
	}

	if *c.sessionFlag != "" && !c.sessionProvisioned {
		base := c.root
		if c.bootstrapBase != "" && !sameTreeIdentity(base, c.bootstrapBase) {
			return fmt.Errorf("bootstrap resolved base %q, but coop init produced %q", c.bootstrapBase, base)
		}
		requestedRoot := filepath.Join(base, *c.sessionFlag)
		if !dirExists(requestedRoot) {
			warnCoopExecCreationDeprecated(&c.warnedCreation)
		}
		c.root, c.rootID, err = provisionCoopExecSession(base, *c.sessionFlag, []string{c.agentHandle}, c.agentHandle, c.cmdName)
		if err != nil {
			return fmt.Errorf("failed to create session root %q: %w", requestedRoot, err)
		}
		c.sessionProvisioned = true
	}

	// Default to the declared session (or collab) when neither --session nor
	// --root was specified. This runs after auto-init so .amqrc exists.
	if c.selectorFree {
		base := c.root // root is the literal .amqrc root (e.g., .agent-mail)
		requestedRoot := filepath.Join(base, c.defaultSession)
		if c.creationDeprecated && !dirExists(requestedRoot) {
			warnCoopExecCreationDeprecated(&c.warnedCreation)
		}
		c.root, c.rootID, err = provisionCoopExecSession(base, c.defaultSession, []string{c.agentHandle}, c.agentHandle, c.cmdName)
		if err != nil {
			return fmt.Errorf("failed to create session root %q: %w", requestedRoot, err)
		}
		c.sessionProvisioned = true
	}

	// Pin the session root to an absolute path before it reaches the wake
	// process and the exported AM_ROOT/AM_BASE_ROOT. A relative root
	// re-resolves against every future cwd of the agent process, silently
	// splitting one session name into per-directory mailbox trees
	// (messages land where no peer is reading).
	c.root, err = absoluteSessionRoot(c.root)
	if err != nil {
		return fmt.Errorf("resolve absolute session root: %w", err)
	}
	// Ensure the agent mailbox exists — but only inside a tree that is
	// provably a queue. A pre-existing directory is not a provisioning
	// target just because it exists (dirExists said nothing about what it
	// is), so classify the layout through a pinned capability first and keep
	// that same capability for the writes.
	if !c.sessionProvisioned {
		if c.managedGuard != nil {
			if err := fsq.ValidateExistingMailboxLayout(c.managedGuard.root, c.agentHandle); err != nil {
				return ActionRequiredError("refusing managed mailbox provisioning: %v", err)
			}
			c.rootID = deliveryRootIdentityToken(c.managedGuard.root)
		} else {
			if c.rootID, err = provisionSelfMailboxInExistingRoot(c.root, c.agentHandle); err != nil {
				return err
			}
		}
	}
	return nil
}

// superviseWakeHelper starts the prepared exact-owner wake helper, binds it,
// waits for readiness, and validates or cleans up its claim. A setup failure
// that is not required returns nil with no helper retained.
func (c *coopExecRun) superviseWakeHelper(wakeCmd *exec.Cmd, readyPath string) error {
	var err error
	c.wakeChildCapability, err = configureAuthoritativeWakeChild(wakeCmd)
	if err == nil && c.wakeChildCapability == nil {
		return fmt.Errorf("prepare exact-owner amq wake supervision returned nil capability")
	}
	if err == nil && c.managedGuard != nil {
		if validateErr := c.managedGuard.Revalidate(); validateErr != nil {
			closeErr := c.wakeChildCapability.Close()
			c.wakeChildCapability = nil
			return ActionRequiredError(
				"refusing changed managed execution options before wake start: %v",
				errors.Join(validateErr, closeErr),
			)
		}
	}
	if err != nil {
		var closeErr error
		if c.wakeChildCapability != nil {
			closeErr = c.wakeChildCapability.Close()
			c.wakeChildCapability = nil
		}
		if closeErr != nil {
			return errors.Join(
				fmt.Errorf("prepare exact-owner amq wake supervision: %w", err),
				fmt.Errorf("cleanup unstarted coop wake capability: %w", closeErr),
			)
		}
		inspection := inspectWakeLock(c.root, c.agentHandle)
		if setupErr := handleCoopWakeSetupFailure(
			*c.requireWakeFlag,
			inspection,
			"prepare exact-owner amq wake supervision",
			c.agentHandle,
			err,
		); setupErr != nil {
			return setupErr
		}
	} else if err := wakeCmd.Start(); err != nil {
		var closeErr error
		if c.wakeChildCapability != nil {
			closeErr = c.wakeChildCapability.Close()
			c.wakeChildCapability = nil
		}
		if closeErr != nil {
			return errors.Join(
				fmt.Errorf("start exact-owner amq wake helper: %w", err),
				fmt.Errorf("cleanup unstarted coop wake capability: %w", closeErr),
			)
		}
		inspection := inspectWakeLock(c.root, c.agentHandle)
		if err := handleCoopWakeSetupFailure(*c.requireWakeFlag, inspection, "start exact-owner amq wake helper", c.agentHandle, err); err != nil {
			return err
		}
	} else {
		c.wakeProc = wakeCmd.Process
		c.wakeWaiter = newWakeProcessWaiter(c.wakeProc)
		if c.wakeChildCapability != nil {
			if err := c.wakeChildCapability.Bind(c.wakeProc); err != nil {
				current := inspectWakeLock(c.root, c.agentHandle)
				c.retainWakeHelperClaim()
				cleanupErr := c.cleanupWakeHelper(current.Exists && current.PID != c.wakeProc.Pid)
				bindErr := fmt.Errorf("bind stable owner-bound wake child: %w", err)
				if cleanupErr == nil {
					return bindErr
				}
				return errors.Join(bindErr, fmt.Errorf("cleanup exact coop wake startup helper: %w", cleanupErr))
			}
		}
		readyErr := waitForWakeReadyWithOwner(
			c.wakeWaiter,
			readyPath,
			c.root,
			c.agentHandle,
			c.earlyOwner,
			wakeReadyTimeout,
		)
		current := inspectWakeLock(c.root, c.agentHandle)
		c.retainWakeHelperClaim()
		otherWake := current.Exists && current.PID != c.wakeProc.Pid
		if readyErr != nil {
			startupErr := readyErr
			if otherWake {
				startupErr = coopWakeStartupConflictError(current, readyErr)
			}
			cleanupErr := c.cleanupWakeHelper(otherWake)
			if cleanupErr != nil {
				return errors.Join(
					startupErr,
					fmt.Errorf("cleanup exact coop wake startup helper: %w", cleanupErr),
				)
			}
			if otherWake || *c.requireWakeFlag {
				return startupErr
			}
			warnOptionalWakeLateReady(c.agentHandle, readyErr)
			c.wakeProc = nil
			c.wakeWaiter = nil
			c.wakeChildCapability = nil
		} else {
			current, claimErr := validatePreparedCoopWakeClaim(
				c.root,
				c.agentHandle,
				c.wakeInjectVia,
				[]string(c.wakeInjectArgFlags),
				*c.earlyOwner,
				c.wakeProc.Pid,
			)
			reused := current.Exists && current.PID != c.wakeProc.Pid
			if !reused {
				c.retainWakeHelperClaim()
			}
			if claimErr != nil {
				cleanupErr := c.cleanupWakeHelper(reused)
				if cleanupErr != nil {
					return errors.Join(
						claimErr,
						fmt.Errorf("cleanup exact coop wake startup helper: %w", cleanupErr),
					)
				}
				return claimErr
			}
			if reused {
				c.wakeReused = true
				if cleanupErr := c.cleanupWakeHelper(true); cleanupErr != nil {
					return fmt.Errorf(
						"finish exact reused-wake startup helper: %w",
						cleanupErr,
					)
				}
				_ = writeStderr("Using existing amq wake (pid %d)\n", current.PID)
				c.wakeProc = nil
				c.wakeWaiter = nil
				c.wakeChildCapability = nil
			} else {
				_ = writeStderr("%s\n", wakeReadyMessage(c.root, c.agentHandle, c.wakeProc.Pid))
			}
			c.wakeOwned = true
		}
	}
	return nil
}

// warnFolderQueueConflict prints one line when amq commands typed in the
// seat will refuse in dir, the folder where the seat works: it runs their
// folder check with the environment env that the seat gets.
func warnFolderQueueConflict(env []string, root, dir string) {
	lookup := func(key string) (string, bool) { return lookupEnv(env, key) }
	pin, err := loadSessionPinFrom(lookup)
	if err != nil {
		return
	}
	local, amqrc, conflict, err := folderQueueConflict(root, pin, func(session string) (string, string, bool, error) {
		return folderMailboxRoot(dir, lookup, session)
	})
	if err != nil || !conflict {
		return
	}
	if amqrc != "" {
		amqrc = " (selected by " + amqrc + ")"
	}
	_ = writeStderr("warning: amq commands typed in %s will refuse: the seat uses %s, but the folder selects %s%s. Pass --root %s to them, or start the seat in another folder.\n",
		dir, root, local, amqrc, shellQuotePosix(root))
}

// execAgent builds the agent environment and argv, applies session naming,
// and replaces the process. It returns only when exec fails, after cleaning
// up the wake helper.
func (c *coopExecRun) execAgent() error {
	var err error
	// A named/default or session-shaped explicit root pins an identity
	// independent of AM_ROOT. A custom sessionless --root clears inherited pins.
	requestedSession := *c.sessionFlag
	if c.selectorFree {
		requestedSession = c.defaultSession
	}
	sessionIdentity := coopSessionIdentity(c.root, requestedSession, *c.rootFlag)
	env := buildCoopExecEnvironment(c.baseEnv, c.root, c.agentHandle, sessionIdentity)

	// Automatic naming uses the resolved session identity. A custom sessionless
	// root has no session prefix and therefore uses only the agent handle.
	namedLabel := coopNamedSessionLabel(sessionIdentity, c.agentHandle)
	execStart := time.Now()
	recordIdentity := codexThreadIdentityRecorder(env)
	if !c.managedCodexDaemon {
		c.agentArgs, err = resolveCodexResumeLaunch(c.binaryPath, c.agentArgs)
		if err != nil {
			return err
		}
	}
	codex := launch.ProviderForExecutable(c.binaryPath) == launch.CodexProvider
	// syscall.Getwd, not os.Getwd: the TUI's cwd is getcwd, not $PWD.
	wd, wdErr := syscall.Getwd()
	if wdErr == nil {
		seatDir := wd
		if codex {
			// Codex works in the folder that -C names, and the folder
			// check goes up from the real folder, not from a link to it.
			seatDir = codexLaunchDir(c.agentArgs, wd)
			if real, err := filepath.EvalSymlinks(seatDir); err == nil {
				seatDir = real
			}
		}
		warnFolderQueueConflict(env, c.root, seatDir)
	}
	named := c.named
	// The effective resume mode, read before naming or recording, and the
	// backend when this launch's wake owns the seat.
	var launchDecision codexLaunchDecision
	if codex && c.managedLaunchNonce == "" && wdErr == nil {
		if launchDecision, err = decideCodexResumeLaunch(c.binaryPath, c.agentArgs, env, wd, named, c.wakeOwned); err != nil {
			return err
		}
	}
	codexMarker, codexHold, codexDecided, embeddedOnly := launchDecision.marker, launchDecision.hold, launchDecision.decided, launchDecision.embeddedOnly
	named.daemonless = embeddedOnly
	var startNamer func(root, handle, createdChatID string)
	// Naming reads the caller's own arguments and decides first: the chat
	// is created only when this launch will be named through the terminal
	// sidecar. In every other case nothing is created and the command line
	// stays the caller's.
	c.agentArgs, startNamer, err = applyCoopNamedBeforeExecAt(named, c.binaryPath, c.terminalFacts, c.agentArgs, namedLabel, execStart, recordIdentity)
	if err != nil {
		return err
	}
	var createdChatID, cursorChatFallback string
	if startNamer != nil {
		createdChatID, cursorChatFallback = cursorCreatedChatIDForNaming(c.binaryPath, env, wd, c.agentArgs)
		if cursorChatFallback != "" {
			_ = writeStderr("%s\n", cursorCreatedChatFallbackLine(cursorChatFallback))
		}
		c.agentArgs = cursorPrependCreatedChatID(c.agentArgs, createdChatID)
	}
	// The thread is recorded only after the Startup marker exists: a
	// recorded thread lets amq-remote admit turns on it, and its guard
	// reads that marker. recordResumedCodexThread records exactly the
	// thread codexResumeSelection selects, or fails the launch.
	_, selected, unresolved := codexResumeSelection(c.agentArgs)
	recorded := codex && selected && !unresolved && !embeddedOnly || c.managedCodexDaemon
	c.agentArgs = launchDecision.resumeArgs(c.binaryPath, c.agentArgs, recorded)
	// A managed plan carries the identity overrides as its own dynamic
	// slots, which the launch wrapper fills.
	if c.managedLaunchNonce == "" {
		c.agentArgs = pinCodexShellIdentity(c.binaryPath, c.agentArgs, env, recorded)
	}
	// On failure from here on, clean up the wake process.
	cleanupAfterError := func(cause error) error {
		cleanupErr := c.cleanupWakeHelper(false)
		if cleanupErr == nil {
			return cause
		}
		return errors.Join(
			cause,
			fmt.Errorf("cleanup exact coop wake helper: %w", cleanupErr),
		)
	}
	// agy's and Grok's prompts show only in their terminal output, so coop
	// exec stays as their terminal instead of exec'ing them. Only a launch
	// whose wake owns the agent's wake keeps the marker: with --no-wake, or
	// beside another owner's wake, the marker is not this launch's to change.
	var relay *osc7501Harness
	if c.wakeOwned && c.managedLaunchNonce == "" {
		relay = osc7501RelayPlan(c.binaryPath, env, term.IsTerminal(int(os.Stdin.Fd())),
			term.IsTerminal(int(os.Stdout.Fd())) && term.IsTerminal(int(os.Stderr.Fd())))
	}
	// The marker follows the final arguments, which determine the harness
	// working directory. It changes only once this launch's wake holds the agent's wake
	// lock, so a launch that loses the race touches no other owner's hold.
	// That wake admits no input until the startup hold is released here, so
	// no doorbell is typed before the marker exists: one typed before the
	// harness starts would wait in the terminal and answer its first prompt.
	startupHeld := false
	if c.wakeOwned {
		gate := func() error {
			if !c.wakeReused {
				return nil
			}
			return c.ensureReusedWakeStartupCapability()
		}
		publishHold := func(marker wakeDialogMarker, hold bool, guard string) error {
			if hold {
				if err := gate(); err != nil {
					return err
				}
			}
			return publishStartupDialogMarker(c.root, c.agentHandle, marker, hold, guard)
		}
		publish := func() error {
			// An old reused wake still handles guarded markers. Only the new
			// unguarded Codex and Pi evidence markers need marker-v1 semantics.
			provider := launch.ProviderForExecutable(c.binaryPath)
			if c.wakeReused && !wakeHasStartupMarkerSemantics(inspectWakeLock(c.root, c.agentHandle).Lock) &&
				launchDialogGuard(c.binaryPath) == "" && (provider == launch.CodexProvider || provider == launch.PiProvider) {
				return publishStartupDialogMarker(c.root, c.agentHandle, wakeDialogMarker{}, false, "")
			}
			switch {
			case c.nativeLaunch != nil:
				marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.ClaudeProvider,
					Kind: claudeNativeStartupKind, Cwd: c.nativeLaunch.Cwd, SessionID: c.nativeLaunch.SessionID,
					Launch: &c.nativeLaunch.Launch}
				return publishHold(marker, true, launch.ClaudeProvider)
			case codexDecided:
				return publishHold(codexMarker, codexHold, launchDecision.guard)
			case c.managedCodexDaemon:
				// No hook releases a daemon seat's marker, and no startup
				// screen can show: launch exec admits the seat on its bound
				// daemon (directory trust, hook review, terminal
				// instructions, update requirements) before Codex starts,
				// -C pins its directory, and its own -c turns the update
				// prompt off. Clear any marker an earlier launch left.
				return publishStartupDialogMarker(c.root, c.agentHandle, wakeDialogMarker{}, false, launchDialogGuard(c.binaryPath))
			case relay != nil && relay.startupGuard != "":
				return publishStartupDialogMarker(c.root, c.agentHandle, wakeDialogMarker{}, false, relay.startupGuard)
			case c.managedLaunchNonce != "":
				return syncStartupDialogMarkerModeGated(c.root, c.agentHandle, c.binaryPath, c.agentArgs, recorded, true, gate)
			}
			return syncStartupDialogMarkerModeGated(c.root, c.agentHandle, c.binaryPath, c.agentArgs, recorded, false, gate)
		}
		if err := publish(); err != nil {
			return cleanupAfterError(fmt.Errorf("record the startup prompt hold: %w", err))
		}
		// A Codex approval marker ends when the Codex process that asked
		// exits, and a Codex daemon outlives the seat's terminal. A launch of
		// another known harness removes it. A Codex launch, also through a
		// user alias, keeps it, because a resume can show the same prompt
		// again, and so does a program AMQ does not know, which may run Codex.
		if name := c.invocation.Harness; name != harness.Codex && name != harness.Other {
			if err := removeHarnessDialogMarker(c.root, c.agentHandle, harness.Codex, "PermissionRequest"); err != nil {
				return cleanupAfterError(fmt.Errorf("remove the Codex approval hold: %w", err))
			}
		}
		_, startupHeld, err = currentStartupDialogMarker(c.root, c.agentHandle)
		if err != nil {
			return cleanupAfterError(fmt.Errorf("read Startup evidence: %w", err))
		}
	} else {
		// A launch that owns no wake still prints the delivery line: with
		// --no-wake, or beside another owner's wake, the hooks treat an
		// attended seat as attended all the same, and the hook doorbell's
		// waiter may be the seat's only ringer.
		writeSeatDeliveryLine(c.root, c.agentHandle)
	}
	if !embeddedOnly && !c.managedCodexDaemon {
		if _, err := recordResumedCodexThread(c.binaryPath, c.agentArgs, recordIdentity); err != nil {
			return cleanupAfterError(err)
		}
	}
	if startNamer != nil {
		if c.invocation.UserAlias != "" && c.terminalFacts.Name == harness.Cursor && dialogGuardEnabled(harness.Cursor) {
			_ = writeStderr("%s\n", coopNamedTUIManualReminder(namedLabel, c.binaryPath, "the alias has no confirmed startup readiness"))
		} else {
			startNamer(c.root, c.agentHandle, createdChatID)
		}
	}
	publishAgentIdentityWithRolePolicy(c.root, c.rootID, c.agentHandle, c.invocation, !c.managedTicketVerified)

	// Managed plans carry their optional signal slots.
	argv := []string{c.cmdName}
	if c.wakeStartupHold != nil && (c.managedLaunchNonce == "" || !startupHeld || c.wakeMarkerOnly) {
		if err := c.wakeStartupHold.Close(); err != nil {
			return cleanupAfterError(fmt.Errorf("release the coop wake startup hold: %w", err))
		}
	}
	argv = append(argv, c.agentArgs...)

	// Replace process. On success, this never returns.
	// On failure, clean up the wake process.
	if c.cleanupWakeReady != nil {
		c.cleanupWakeReady()
	}
	finalOwner, ownerErr := captureAuthoritativeCurrentWakeOwner()
	if ownerErr != nil {
		return cleanupAfterError(fmt.Errorf("capture final coop wake owner: %w", ownerErr))
	}
	if c.earlyOwner != nil && *c.earlyOwner != finalOwner {
		return cleanupAfterError(fmt.Errorf("coop exec process identity changed after owner-bound wake start"))
	}
	encodedOwner, ownerErr := encodeWakeOwnerEnv(finalOwner)
	if ownerErr != nil {
		return cleanupAfterError(fmt.Errorf("encode final wake owner: %w", ownerErr))
	}
	env = setEnvVar(unsetEnvVar(env, envWakeOwner), envWakeOwner, encodedOwner)
	noWake := c.noWakeFlag != nil && *c.noWakeFlag
	env, ownerErr = withDirectSeatHostOwner(env, c.root, c.agentHandle, finalOwner, noWake)
	if ownerErr != nil {
		return cleanupAfterError(fmt.Errorf("encode direct seat host owner: %w", ownerErr))
	}
	env = unsetEnvVar(env, envClaudeNativeLaunch)
	if c.nativeLaunch != nil {
		encoded, err := json.Marshal(c.nativeLaunch)
		if err != nil {
			return cleanupAfterError(err)
		}
		env = setEnvVar(env, envClaudeNativeLaunch, string(encoded))
	}
	recordHarness := c.invocation.Harness
	if c.invocation.Wrapper != "" {
		recordHarness = launch.ProviderForExecutable(c.binaryPath)
	}
	_ = recordExecIdentity(recordHarness, env)
	if c.managedLaunchNonce == "" {
		env = codexDaemonSeatEnv(c.binaryPath, env, recorded)
	}
	var execErr error
	switch {
	case c.managedLaunchNonce != "":
		if startupHeld && !c.wakeMarkerOnly {
			env, err = carryLaunchStartupHold(env, c.wakeStartupHold)
			if err != nil {
				return cleanupAfterError(fmt.Errorf("carry the managed startup hold: %w", err))
			}
		}
		execErr = reexecManagedLaunchWrapper(c.root, c.agentHandle, c.managedLaunchNonce, c.binaryPath, argv, env, c.executionOptions)
	case relay != nil:
		log, _ := openCoopWakeOutput(c.root, c.agentHandle)
		sink, sinkErr := newOSC7501Sink(c.root, c.agentHandle, *relay, log)
		if sinkErr != nil {
			_ = writeStderr("warning: cannot watch %s's prompts (%v); a doorbell can answer %s's permission prompt\n", relay.name, sinkErr, relay.name)
			execErr = coopExecProcess(c.binaryPath, argv, env)
			break
		}
		if relay.env != nil {
			env = relay.env(env)
		}
		execErr = runOSC7501Relay(c.binaryPath, argv, env, sink)
		_ = sink.Close()
	default:
		if startupHeld {
			if flushErr := flushStartupTerminalInput(); flushErr != nil {
				_ = writeStderr("warning: cannot flush pending startup input (%v); starting provider\n", flushErr)
			}
		}
		execErr = coopExecProcess(c.binaryPath, argv, env)
	}
	if execErr == nil {
		execErr = fmt.Errorf("exec returned without replacing process")
	}
	return cleanupAfterError(execErr)
}

// reexecManagedLaunchWrapper preserves the coop exec PID while moving the
// final trust revalidation and conversation acknowledgement directly next to
// the provider exec boundary.
func reexecManagedLaunchWrapper(root, handle, nonce, binaryPath string, argv, env []string, options *launch.PrepareExecutionOptions) error {
	current, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve current amq executable for managed launch: %w", err)
	}
	amqPath, err := coopWakeExecutionPath(current)
	if err != nil {
		return err
	}
	wrapperArgv := []string{
		amqPath, "__launch-exec", "--root", root, "--handle", handle,
		"--nonce", nonce, "--target", binaryPath,
	}
	if options != nil {
		encoded, err := encodeManagedExecutionOptions(*options)
		if err != nil {
			return fmt.Errorf("encode managed execution options: %w", err)
		}
		wrapperArgv = append(wrapperArgv, "--"+managedExecutionOptionsFlag, encoded)
	}
	wrapperArgv = append(wrapperArgv, "--")
	wrapperArgv = append(wrapperArgv, argv...)
	return coopExecProcess(amqPath, wrapperArgv, env)
}

type managedExecutionGuard struct {
	root    *fsq.DeliveryRoot
	handle  string
	nonce   string
	options *launch.PrepareExecutionOptions
	closed  bool
}

func acquireManagedExecutionGuard(rootPath, handle, nonce string, options *launch.PrepareExecutionOptions) (*managedExecutionGuard, error) {
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		return nil, fmt.Errorf("open existing ticket-bound root: %w", err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		return nil, err
	}
	if err := fsq.ValidateExistingMailboxLayout(root, handle); err != nil {
		_ = root.Close()
		return nil, err
	}
	guard := &managedExecutionGuard{root: root, handle: handle, nonce: nonce, options: options}
	if err := launch.AwaitParentLaunch(root, nonce); err != nil {
		return nil, errors.Join(err, guard.Close())
	}
	if err := guard.Revalidate(); err != nil {
		return nil, errors.Join(err, guard.Close())
	}
	return guard, nil
}

func (guard *managedExecutionGuard) Revalidate() error {
	if guard == nil || guard.closed || guard.root == nil {
		return fmt.Errorf("managed execution guard is not active")
	}
	return launch.ValidateExecutionOptions(guard.root, guard.handle, guard.nonce, guard.options)
}

func (guard *managedExecutionGuard) Close() error {
	if guard == nil || guard.closed {
		return nil
	}
	guard.closed = true
	return guard.root.Close()
}

// provisionSelfMailboxInExistingRoot provisions one agent mailbox inside a
// pre-existing root, refusing trees that are not queues. The pinned
// capability opened for classification is retained through the writes, so the
// lexical root cannot be aliased between validation and provisioning.
func provisionSelfMailboxInExistingRoot(root, agentHandle string) (string, error) {
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return "", fmt.Errorf("inspect root %q: %w", root, err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return "", fmt.Errorf("open root %q: %w", root, err)
	}
	defer func() { _ = deliveryRoot.Close() }()

	state, err := deliveryRoot.ClassifyLayout()
	if err != nil {
		return "", fmt.Errorf("refusing to provision in %q: %w", root, err)
	}
	switch state {
	case fsq.LayoutForeign:
		return "", NotFoundError(
			"root %q exists but is not an initialized AMQ queue root (no agents/ directory); "+
				"point --root at an existing queue, or create one with: amq init --root %s --agents %s",
			root, shellQuoteArg(root), shellQuoteArg(agentHandle),
		)
	case fsq.LayoutEmpty, fsq.LayoutInitialized:
		// Empty pre-made directories provision the same full tree a missing
		// root gets today; initialized roots idempotently gain any missing
		// top-level directories so a partial tree converges to a valid one.
		if err := deliveryRoot.EnsureRootDirs(); err != nil {
			return "", fmt.Errorf("failed to ensure root layout at %q: %w", root, err)
		}
	}
	if err := deliveryRoot.EnsureAgentDirs(agentHandle); err != nil {
		return "", fmt.Errorf("failed to ensure mailbox for %s: %w", agentHandle, err)
	}
	return deliveryRootIdentityToken(deliveryRoot), nil
}

func exactCoopWakeHelperClaim(
	proc *os.Process,
	current wakeLockInspection,
) *wakeLockInspection {
	if proc == nil ||
		!current.Exists ||
		current.PID != proc.Pid ||
		current.Lock.Generation == "" {
		return nil
	}
	switch current.Status {
	case wakeLockValid, wakeLockStale:
	default:
		return nil
	}
	switch classifyPersistedWakeClaim(current) {
	case wakeClaimGeneric, wakeClaimAuthoritative:
		retained := current
		return &retained
	default:
		return nil
	}
}

type retainedCoopWakeHelperClaim struct {
	inspection wakeLockInspection
	agentDir   *wakeAgentDir
}

func (claim *retainedCoopWakeHelperClaim) Close() error {
	if claim == nil || claim.agentDir == nil {
		return nil
	}
	err := claim.agentDir.Close()
	claim.agentDir = nil
	return err
}

func captureRetainedCoopWakeHelperClaim(
	proc *os.Process,
	root, me string,
) (*retainedCoopWakeHelperClaim, error) {
	agentDir, err := openExistingCoopWakeAgentDir(root, me)
	if err != nil || agentDir == nil {
		return nil, err
	}
	var current wakeLockInspection
	if err := agentDir.withFD(func(dirfd int) error {
		current = inspectWakeLockAt(dirfd, agentDir, root, me)
		return nil
	}); err != nil {
		return nil, errors.Join(err, agentDir.Close())
	}
	retained := exactCoopWakeHelperClaim(proc, current)
	if retained == nil {
		return nil, agentDir.Close()
	}
	return &retainedCoopWakeHelperClaim{inspection: *retained, agentDir: agentDir}, nil
}

func validatePreparedCoopWakeClaim(
	root string,
	me string,
	injectVia string,
	injectArgs []string,
	owner wakeOwner,
	helperPID int,
) (wakeLockInspection, error) {
	agentDir, err := openExistingCoopWakeAgentDir(root, me)
	if err != nil {
		return wakeLockInspection{}, err
	}
	if agentDir == nil {
		return wakeLockInspection{}, fmt.Errorf("prepared coop wake agent directory is missing")
	}
	defer func() { _ = agentDir.Close() }()

	var current wakeLockInspection
	err = withWakeMutationScopeInDir(agentDir, wakeGuardExisting, func(scope *wakeMutationScope) error {
		dirfd, scopedAgentDir, err := scope.location()
		if err != nil {
			return err
		}
		agentDir = scopedAgentDir
		if err := validateWakeStateAgentDirAt(dirfd, agentDir); err != nil {
			return err
		}
		current = inspectWakeLockAt(dirfd, agentDir, root, me)
		if !confirmedLiveWake(current) {
			return fmt.Errorf("prepared coop wake is not a confirmed live wake")
		}
		if current.PID != helperPID && injectVia == "" {
			return fmt.Errorf(
				"generic coop wake readiness resolved to unrelated pid %d",
				current.PID,
			)
		}
		if injectVia == "" {
			return nil
		}
		if classifyPersistedWakeClaim(current) != wakeClaimAuthoritative {
			return fmt.Errorf("prepared inject-via wake is not an authoritative owner claim")
		}
		target, err := validateAuthoritativeWakeClaimPairAt(scope, current)
		if err != nil {
			return fmt.Errorf("validate prepared inject-via owner claim: %w", err)
		}
		if !sameWakeOwner(current.Lock.Owner, &owner) ||
			!sameWakeOwner(target.Owner, &owner) {
			return fmt.Errorf("prepared inject-via wake belongs to a different exact owner")
		}
		requested, err := newWakeTarget(root, me, injectVia, injectArgs)
		if err != nil {
			return fmt.Errorf("rebuild requested inject-via target: %w", err)
		}
		requested.Owner = &owner
		if !sameWakeInjectorIdentity(target, requested) {
			return fmt.Errorf("prepared inject-via wake uses a different injector path or fixed arguments")
		}
		return nil
	})
	return current, err
}

func cleanupCoopWakeStartupHelper(
	proc *os.Process,
	waiter *wakeProcessWaiter,
	capability *authoritativeWakeChildCapability,
	owner *wakeOwner,
	root string,
	me string,
	preservePersistedClaim bool,
	helperClaim *retainedCoopWakeHelperClaim,
) error {
	if helperClaim != nil {
		defer func() { _ = helperClaim.Close() }()
	}
	if proc == nil {
		if capability == nil {
			return nil
		}
		return capability.Close()
	}
	if !preservePersistedClaim {
		return cleanupStartedWakeHelper(proc, waiter, capability, owner, root, me, helperClaim)
	}
	if waiter == nil {
		return fmt.Errorf("coop wake startup helper waiter is missing")
	}
	if capability == nil {
		return fmt.Errorf("coop wake startup helper capability is missing")
	}
	// The persisted claim belongs to another exact process. Stop and join only
	// this startup helper; never run claim cleanup against the reused generation.
	stopErr := capability.Stop()
	waitErr := waiter.waitForExit(wakeProcessExitTimeout)
	closeErr := capability.Close()
	return errors.Join(stopErr, waitErr, closeErr)
}

func confirmedLiveWake(inspection wakeLockInspection) bool {
	return inspection.Exists &&
		inspection.Status == wakeLockValid &&
		inspection.IdentityConfirmed &&
		inspection.Process.Running
}

func warnOptionalWakeLateReady(handle string, cause error) {
	_ = writeStderr("warning: failed to prepare amq wake: %v; %s\n", cause, managedDoorbellRemedyFor(handle))
}

func handleCoopWakeSetupFailure(requireWake bool, inspection wakeLockInspection, action, handle string, cause error) error {
	if requireWake || confirmedLiveWake(inspection) {
		return fmt.Errorf("%s: %w", action, cause)
	}
	_ = writeStderr("warning: %s: %v; %s\n", action, cause, managedDoorbellRemedyFor(handle))
	return nil
}

func buildCoopWakeArgs(agentHandle, root, injectMode, harness, injectVia string, injectArgs []string, readyFile string) []string {
	args := []string{
		"--no-update-check",
		"wake",
		"--me", agentHandle,
		"--root", root,
		"--baseline-existing",
		"--interrupt-cmd", "none",
		"--refuse-unverified-wake",
	}
	if injectMode != "" && injectMode != wakeInjectModeAuto {
		args = append(args, "--inject-mode", injectMode)
	}
	if harness != "" {
		args = append(args, "--harness", harness)
	}
	if injectVia != "" {
		args = append(args, "--inject-via", injectVia)
		for _, arg := range injectArgs {
			args = append(args, "--inject-arg", arg)
		}
	}
	if readyFile != "" {
		args = append(args, "--ready-file", readyFile)
		if injectVia != "" {
			// Only an exact owner-bound inject-via claim has persisted owner
			// metadata that can prove reuse belongs to this coop process.
			args = append(args, "--accept-existing-wake")
		}
	}
	return args
}

func newWakeReadyFile() (string, func(), error) {
	dir, err := os.MkdirTemp("", "amq-wake-ready-")
	if err != nil {
		return "", nil, err
	}
	return filepath.Join(dir, "ready"), func() { _ = os.RemoveAll(dir) }, nil
}

type wakeProcessWaiter struct {
	done  chan struct{}
	state *os.ProcessState
	err   error
}

func newWakeProcessWaiter(proc *os.Process) *wakeProcessWaiter {
	waiter := &wakeProcessWaiter{done: make(chan struct{})}
	go func() {
		waiter.state, waiter.err = proc.Wait()
		close(waiter.done)
	}()
	return waiter
}

func (waiter *wakeProcessWaiter) waitForExit(timeout time.Duration) error {
	if waiter == nil {
		return fmt.Errorf("amq wake process waiter missing")
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-waiter.done:
		return nil
	case <-timer.C:
		return fmt.Errorf("amq wake did not exit within %s", timeout)
	}
}

func waitForWakeReadyWithOwner(
	waiter *wakeProcessWaiter,
	readyPath string,
	root string,
	me string,
	requestedOwner *wakeOwner,
	timeout time.Duration,
) error {
	if waiter == nil {
		return fmt.Errorf("amq wake process waiter missing")
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	for {
		if ready, err := validateWakeReadyFileAgainstOwner(root, me, readyPath, requestedOwner); err != nil {
			return fmt.Errorf("validate wake readiness: %w", err)
		} else if ready {
			return nil
		}

		select {
		case <-waiter.done:
			if ready, readyErr := validateWakeReadyFileAgainstOwner(root, me, readyPath, requestedOwner); readyErr != nil {
				return fmt.Errorf("validate wake readiness: %w", readyErr)
			} else if ready {
				return nil
			}
			if waiter.err != nil {
				return fmt.Errorf("amq wake exited before becoming ready: %w", waiter.err)
			}
			return fmt.Errorf("amq wake exited before becoming ready")
		case <-timer.C:
			return fmt.Errorf("amq wake did not become ready within %s", timeout)
		case <-ticker.C:
		}
	}
}

func terminateWakeHelperProcess(proc *os.Process, waiter *wakeProcessWaiter, root, me string) error {
	if proc == nil || waiter == nil {
		return nil
	}
	agentDir, err := openExistingCoopWakeAgentDir(root, me)
	if err != nil {
		_ = killWakeHelperProcessWithHandle(proc)
		if waitErr := waiter.waitForExit(wakeProcessExitTimeout); waitErr != nil {
			return errors.Join(err, waitErr)
		}
		return err
	}
	if agentDir == nil {
		_ = killWakeHelperProcessWithHandle(proc)
		if err := waiter.waitForExit(wakeProcessExitTimeout); err != nil {
			return err
		}
		// No directory capability existed before termination. A directory and
		// lock published afterward may belong to a successor, so preserve it for
		// the ordinary stale-lock recovery path instead of reopening by pathname.
		return nil
	}
	defer func() { _ = agentDir.Close() }()
	var expected wakeLockInspection
	if err := agentDir.withFD(func(dirfd int) error {
		expected = inspectWakeLockAt(dirfd, agentDir, root, me)
		return nil
	}); err != nil {
		_ = killWakeHelperProcessWithHandle(proc)
		if waitErr := waiter.waitForExit(wakeProcessExitTimeout); waitErr != nil {
			return errors.Join(err, waitErr)
		}
		return err
	}
	return terminateWakeHelperProcessInDir(proc, waiter, root, me, agentDir, expected)
}

func terminateWakeHelperProcessInDir(
	proc *os.Process,
	waiter *wakeProcessWaiter,
	root, me string,
	agentDir *wakeAgentDir,
	expected wakeLockInspection,
) error {
	if proc == nil || waiter == nil || agentDir == nil {
		return fmt.Errorf("retained wake helper cleanup capability is incomplete")
	}
	ownedGeneration := confirmedLiveWake(expected) && expected.PID == proc.Pid && expected.Lock.Generation != ""
	_ = killWakeHelperProcessWithHandle(proc)
	if err := waiter.waitForExit(wakeProcessExitTimeout); err != nil {
		return err
	}
	if ownedGeneration {
		return cleanupTerminatedWakeLockInDir(agentDir, expected)
	}
	return cleanupTerminatedWakeLockForPIDInDir(agentDir, root, me, proc.Pid)
}

func cleanupStartedWakeHelper(
	proc *os.Process,
	waiter *wakeProcessWaiter,
	capability *authoritativeWakeChildCapability,
	owner *wakeOwner,
	root string,
	me string,
	helperClaim *retainedCoopWakeHelperClaim,
) error {
	if owner == nil {
		if helperClaim != nil {
			return terminateWakeHelperProcessInDir(
				proc,
				waiter,
				root,
				me,
				helperClaim.agentDir,
				helperClaim.inspection,
			)
		}
		return terminateWakeHelperProcess(proc, waiter, root, me)
	}
	return terminateAuthoritativeWakeHelperProcessForClaim(
		proc,
		waiter,
		capability,
		root,
		me,
		*owner,
		helperClaim,
	)
}

func terminateAuthoritativeWakeHelperProcessForClaim(
	proc *os.Process,
	waiter *wakeProcessWaiter,
	capability *authoritativeWakeChildCapability,
	root string,
	me string,
	owner wakeOwner,
	helperClaim *retainedCoopWakeHelperClaim,
) error {
	if capability == nil {
		return fmt.Errorf("stable owner-bound wake child capability is missing")
	}
	var claimErr error
	if helperClaim != nil {
		if helperClaim.agentDir == nil {
			claimErr = fmt.Errorf("retained helper agent directory is missing")
		} else {
			claimErr = helperClaim.agentDir.withFD(func(dirfd int) error {
				current := inspectWakeLockAt(dirfd, helperClaim.agentDir, root, me)
				if !sameWakeLockGeneration(helperClaim.inspection, current) {
					return fmt.Errorf("generic helper wake claim changed before termination")
				}
				return nil
			})
		}
	}
	stopErr := capability.Stop()
	var waitErr error
	switch {
	case proc == nil:
		waitErr = fmt.Errorf("stable owner-bound wake child process is missing")
	case waiter == nil:
		waitErr = fmt.Errorf("stable owner-bound wake child waiter is missing")
	default:
		waitErr = waiter.waitForExit(wakeProcessExitTimeout)
	}
	closeErr := capability.Close()

	if waitErr == nil && helperClaim != nil && claimErr == nil {
		switch classifyPersistedWakeClaim(helperClaim.inspection) {
		case wakeClaimAuthoritative:
			claimErr = rollbackAuthoritativeWakeClaimInDir(helperClaim.agentDir, root, me, owner, helperClaim.inspection)
		case wakeClaimGeneric:
			claimErr = cleanupTerminatedWakeLockInDir(helperClaim.agentDir, helperClaim.inspection)
		case wakeClaimAbsent:
		default:
			claimErr = fmt.Errorf("retained helper wake claim is unverified; preserving it")
		}
	}
	return errors.Join(stopErr, waitErr, closeErr, claimErr)
}

func rollbackAuthoritativeWakeClaimInDir(
	agentDir *wakeAgentDir,
	root, me string,
	owner wakeOwner,
	expected wakeLockInspection,
) error {
	currentOwner, err := captureAuthoritativeCurrentWakeOwner()
	if err != nil {
		return err
	}
	if currentOwner != owner {
		return fmt.Errorf("current process is not the exact owner authorized for wake rollback")
	}
	return withWakeMutationScopeInDir(agentDir, wakeGuardExisting, func(scope *wakeMutationScope) error {
		dirfd, scopedAgentDir, err := scope.location()
		if err != nil {
			return err
		}
		agentDir = scopedAgentDir
		current := inspectWakeLockAt(dirfd, agentDir, root, me)
		if !current.Exists {
			return nil
		}
		if !sameWakeLockGeneration(expected, current) {
			return nil
		}
		if classifyPersistedWakeClaim(current) != wakeClaimAuthoritative ||
			!sameWakeOwner(current.Lock.Owner, &owner) {
			return fmt.Errorf("wake claim changed before exact owner rollback")
		}
		relation, relationErr := retainedWakeAgentDirRelationAt(agentDir, dirfd)
		if relationErr != nil {
			return newWakeStateBoundInconclusiveError(relationErr)
		}
		switch relation {
		case wakeAgentDirCanonical:
		case wakeAgentDirDetached:
			if current.Status != wakeLockStale {
				return fmt.Errorf("owner-bound wake is not conclusively absent after helper stop")
			}
			return removeAuthoritativeWakeClaimAt(scope, current, nil)
		case wakeAgentDirInconclusive:
			return newWakeStateBoundInconclusiveError(
				fmt.Errorf("wake agent directory relation is inconclusive after helper stop"),
			)
		default:
			return newWakeStateBoundInconclusiveError(
				fmt.Errorf("unknown wake agent directory relation %d", relation),
			)
		}
		target, err := validateAuthoritativeWakeClaimPairAt(scope, current)
		if err != nil {
			return err
		}
		if current.Status != wakeLockStale {
			return fmt.Errorf("owner-bound wake is not conclusively absent after helper stop")
		}
		return removeAuthoritativeWakeClaimAt(scope, current, &target)
	})
}

func cleanupTerminatedWakeLockInDir(agentDir *wakeAgentDir, expected wakeLockInspection) error {
	return withWakeMutationScopeInDir(agentDir, wakeGuardExisting, func(scope *wakeMutationScope) error {
		dirfd, scopedAgentDir, err := scope.location()
		if err != nil {
			return err
		}
		agentDir = scopedAgentDir
		current := inspectWakeLockAt(dirfd, agentDir, expected.Root, expected.Agent)
		if !sameWakeLockGeneration(expected, current) {
			return nil
		}
		if current.Status != wakeLockStale {
			return fmt.Errorf("terminated wake lock is not proven stale: %s", current.Status)
		}
		if err := validateWakeLockStaleRemovalAtForTermination(dirfd, agentDir, current); err != nil {
			return err
		}
		return removeWakeLockIfUnchangedGuardedAt(scope, current)
	})
}

func cleanupTerminatedWakeLockForPIDInDir(
	agentDir *wakeAgentDir,
	root, me string,
	terminatedPID int,
) error {
	return withWakeMutationScopeInDir(agentDir, wakeGuardExisting, func(scope *wakeMutationScope) error {
		dirfd, scopedAgentDir, err := scope.location()
		if err != nil {
			return err
		}
		agentDir = scopedAgentDir
		current := inspectWakeLockAt(dirfd, agentDir, root, me)
		if !current.Exists || current.PID != terminatedPID || current.Lock.Generation == "" {
			return nil
		}
		if current.Status != wakeLockStale {
			return fmt.Errorf("terminated wake lock is not proven stale: %s", current.Status)
		}
		if err := validateWakeLockStaleRemovalAtForTermination(dirfd, agentDir, current); err != nil {
			return err
		}
		return removeWakeLockIfUnchangedGuardedAt(scope, current)
	})
}

func wakeReadyMessage(root, agentHandle string, startedPID int) string {
	if inspection := inspectWakeLock(root, agentHandle); inspection.Status == wakeLockValid && inspection.PID != 0 && inspection.PID != startedPID {
		return fmt.Sprintf("Using existing amq wake (pid %d)", inspection.PID)
	}
	return fmt.Sprintf("Started amq wake (pid %d)", startedPID)
}

// resolveCoopAmbientSessionBase returns the base selected by an inherited AMQ
// context. A complete pin owns routing; otherwise AM_ROOT keeps its normal
// precedence and is classified as either a base or a session root. Callers use
// the project/global fallback only when no ambient context exists.
func resolveCoopAmbientSessionBase() (string, bool, error) {
	pin, err := loadSessionPin()
	if err != nil {
		return "", false, err
	}
	if pin.Present {
		if err := validateLegacySessionPinRoot(pin); err != nil {
			return "", false, err
		}
		if pin.IdentityPin {
			ambientRoot := strings.TrimSpace(os.Getenv(envRoot))
			if ambientRoot == "" {
				ambientRoot = pin.ExpectedRoot
			}
			if err := verifyRootUnderBase(
				pin.BaseRoot,
				pin.BaseRootID,
				pin.Session,
				ambientRoot,
				pin.RootID,
			); err != nil {
				return "", false, err
			}
		}
		return pin.BaseRoot, true, nil
	}

	ambientRoot := strings.TrimSpace(os.Getenv(envRoot))
	if ambientRoot == "" {
		return "", false, nil
	}
	return absPath(baseRootOf(ambientRoot)), true, nil
}

// splitDashDash splits args at the first "--" separator.
// Returns (before, after) where "--" itself is excluded from both.
func splitDashDash(args []string) ([]string, []string) {
	for i, arg := range args {
		if arg == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}

// checkCoopExecRoleConflict prevents a resume from replacing a different
// non-empty role already recorded for the seat.
func checkCoopExecRoleConflict(root, handle, requested string) error {
	recorded, err := agentidentity.Read(root, handle)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return ActionRequiredError("read the recorded seat role: %v", err)
	}
	if recorded.Launch == nil || recorded.Launch.Role == "" || recorded.Launch.Role == requested {
		return nil
	}
	return UsageError("--role %q conflicts with recorded role %q", requested, recorded.Launch.Role)
}

// publishAgentIdentity records which harness is about to run as handle in the
// handle's existing mailbox below root, so other agents see the handle as
// observed. rootID is the root's identity token captured when the root was
// selected; the record is written only through a capability whose directory
// still has that identity, so a root replaced after selection never receives
// it. It is discovery metadata only; a failure warns and never stops the
// start.
func publishAgentIdentity(root, rootID, handle string, invocation harness.Invocation) {
	publishAgentIdentityWithRolePolicy(root, rootID, handle, invocation, true)
}

func publishAgentIdentityWithRolePolicy(root, rootID, handle string, invocation harness.Invocation, preserveRecordedRole bool) {
	err := func() error {
		admission, err := admitZapGate(root)
		if err != nil {
			return err
		}
		defer admission.Release()
		identity, err := fsq.SnapshotDeliveryRoot(root)
		if err != nil {
			return err
		}
		deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
		if err != nil {
			return err
		}
		defer func() { _ = deliveryRoot.Close() }()
		if verifyTreeIdentityInfo(deliveryRoot.FileInfo(), rootID) != TreeRelationSame {
			return fmt.Errorf("root %s is not the directory selected for this agent", root)
		}
		rec := agentidentity.New(handle, invocation.Harness, invocation.Wrapper, time.Now())
		rec.UserAlias = invocation.UserAlias
		rec.Launch = invocation.Launch
		if preserveRecordedRole {
			recorded, readErr := agentidentity.ReadPinned(deliveryRoot, handle)
			if readErr == nil && recorded.Launch != nil && recorded.Launch.Role != "" {
				requestedRole := ""
				if rec.Launch != nil {
					requestedRole = rec.Launch.Role
				}
				if requestedRole != recorded.Launch.Role {
					if requestedRole != "" {
						_ = writeStderr("warning: keeping recorded role %q for %s instead of requested role %q\n", recorded.Launch.Role, handle, requestedRole)
					}
					if rec.Launch == nil {
						rec.Launch = &agentidentity.LaunchFacts{}
					} else {
						launchFacts := *rec.Launch
						rec.Launch = &launchFacts
					}
					rec.Launch.Role = recorded.Launch.Role
				}
			}
		}
		return agentidentity.Publish(deliveryRoot, rec)
	}()
	if err != nil {
		_ = writeStderr("warning: cannot record that %s runs as %s: %v\n", invocation.Harness, handle, err)
	}
}
