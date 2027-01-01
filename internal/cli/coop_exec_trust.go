//go:build darwin || linux

package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/codexlaunch"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"golang.org/x/sys/unix"
)

// wakeDialogStartupEvent marks a .wake.dialog that coop exec writes before
// it execs a harness that may show a startup prompt. A doorbell at the trust
// dialog ends the session: Claude Code's Enter picks "No, exit", and Codex
// quits. A doorbell at Codex's update prompt runs the upgrade. Startup holds
// release on launch-specific provider evidence, exact provider exit, the
// bounded evidence fallback, exact operator close, or a later clear
// launch. A Codex marker never closes on a shared trust record or marker age
// alone. Launches without an automatic evidence path keep plain-doorbell behavior.
const wakeDialogStartupEvent = "Startup"

// wakeStartupKindUpdate marks a Codex Startup marker written only because
// the update prompt could not be ruled out (startupDialogMarkerFor). No
// Codex record shows that prompt closed. Release needs launch-specific
// dialog or rollout evidence, or the exact operator close.
const wakeStartupKindUpdate = "update_prompt"

// wakeStartupKindReview marks a Codex Startup marker for a release that
// reviews hooks after its trust screen (codexHookReviewSince): the
// directory trust is not recorded, or Codex's own hooks/list did not show
// that no hook needs review. A trust record does not show that the hook
// review closed. Release needs launch-specific dialog or rollout evidence,
// or the exact operator close.
const wakeStartupKindReview = "hook_review"

// wakeStartupKindResumeDir marks a Codex Startup marker for a resume or
// fork that does not resume in the launch directory: with tui.resume_cwd
// "session" Codex resumes in the thread's own directory, whose trust and
// hooks AMQ does not check, and a mode AMQ cannot read may ask which
// directory to use. Release needs launch-specific dialog or rollout
// evidence, or the exact operator close.
const wakeStartupKindResumeDir = "resume_dir"

// startupTrust is what the harness's own trust record says about a
// directory.
type startupTrust uint8

const (
	// startupTrustUnknown: the record cannot be read or does not decide.
	// coop exec writes no trust marker for it, and an open marker stays
	// open; a Codex release that reviews hooks, or one AMQ cannot verify,
	// still gets a marker (startupDialogMarkerFor).
	startupTrustUnknown startupTrust = iota
	// startupTrustPending: the harness will show (or still shows) its
	// trust dialog for the directory.
	startupTrustPending
	// startupTrustAccepted: the harness records that it trusts the
	// directory, so a new launch need not hold for folder trust.
	startupTrustAccepted
)

// startupTrustDialog returns the harness and directory a harness started
// as binaryPath with args in wd checks trust for, and what its record says
// now. A launch that shows no trust dialog reads as unknown.
func startupTrustDialog(binaryPath string, args []string, wd string) (harness, dir string, trust startupTrust) {
	switch launch.ProviderForExecutable(binaryPath) {
	case launch.ClaudeProvider:
		// Print mode runs no interactive session and asks nothing.
		if printMode(args) {
			return "", "", startupTrustUnknown
		}
		harness, dir = launch.ClaudeProvider, wd
	case launch.CodexProvider:
		// A subcommand other than a TUI resume or fork runs no TUI start,
		// and --remote checks trust on an app-server AMQ does not see.
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "--" || !strings.HasPrefix(arg, "-") {
				if arg != "--" && codexSubcommands[arg] && arg != "resume" && arg != "fork" {
					return "", "", startupTrustUnknown
				}
				break
			}
			if flag, _, inline := strings.Cut(arg, "="); codexValueOptions[flag] && !inline {
				i++
			}
		}
		if codexArgsHaveRemote(args) {
			return "", "", startupTrustUnknown
		}
		harness, dir = launch.CodexProvider, codexLaunchDir(args, wd)
	case launch.PiProvider:
		if printMode(args) {
			return "", "", startupTrustUnknown
		}
		for _, arg := range args {
			if arg == "--approve" || arg == "-a" {
				return launch.PiProvider, wd, startupTrustAccepted
			}
		}
		// Unknown and explicitly denied Pi trust both start with a hold.
		return launch.PiProvider, wd, startupTrustPending
	case launch.CursorProvider:
		if printMode(args) {
			return "", "", startupTrustUnknown
		}
		// Trust can be followed by MCP or sandbox prompts. Only the
		// session-ready hook or a human submission releases this hold.
		return "cursor", wd, startupTrustPending
	default:
		return "", "", startupTrustUnknown
	}
	return harness, dir, readStartupTrust(harness, dir)
}

// startupEvidenceAvailable admits only launch shapes with automatic Startup
// release evidence. A managed Pi ticket supplies its identity in the
// launch wrapper; a hand-started launch must already name it in provider argv.
func startupEvidenceAvailable(binaryPath string, args []string, managed bool) bool {
	provider := launch.ProviderForExecutable(binaryPath)
	switch provider {
	case launch.ClaudeProvider:
		return false
	case launch.PiProvider:
		if printMode(args) || (!managed && startupProviderSessionID(args) == "") {
			return false
		}
		for _, arg := range args {
			if arg == "-ne" || arg == "--no-extensions" {
				return false
			}
		}
		return providerReleaseAtLeast(binaryPath, "1.8.0")
	case launch.CursorProvider:
		return !printMode(args) && dialogGuardEnabled(harness.Cursor)
	case launch.CodexProvider:
		wd, err := os.Getwd()
		if err != nil {
			return false
		}
		name, _, _ := startupTrustDialog(binaryPath, args, wd)
		if name != launch.CodexProvider {
			return false
		}
		at, known := codexResumeOrFork(args)
		if !known {
			return false
		}
		if at >= 0 {
			_, selected, unresolved := codexResumeSelection(args)
			if !selected || unresolved {
				return false
			}
		}
		_, available := codexStartupEvidence(binaryPath, args, wd, false)
		return available
	default:
		return false
	}
}

func providerReleaseAtLeast(binaryPath, floor string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), codexVersionProbeTimeout)
	defer cancel()
	output, err := harness.ProbeVersion(ctx, binaryPath)
	if err != nil {
		return false
	}
	got, ok := parseCodexVersion(output)
	if !ok {
		return false
	}
	minimum, ok := parseCodexVersion(floor)
	return ok && !codexVersionNewer(minimum, got)
}

func codexStartupEvidence(binaryPath string, args []string, wd string, recorded bool) (sessionMeta, available bool) {
	if dialogGuardEnabled(harness.Codex) {
		return false, true
	}
	installed, known := codexInstalledVersion(binaryPath)
	if !known || codexVersionNewer([3]uint64{0, 178, 0}, installed) {
		return false, available
	}
	at, known := codexResumeOrFork(args)
	if !known || at >= 0 {
		return false, available
	}
	physical, ok := codexPhysicalLaunchDir(args, wd)
	if !ok {
		return false, available
	}
	probe := probeCodexStartup(binaryPath, args, wd, physical, recorded)
	if probe.configRead && probe.ephemeral {
		return false, false
	}
	if !probe.configRead {
		return false, available
	}
	return true, true
}

// Claude and Cursor both use -p or --print for noninteractive output.
func printMode(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "--":
			return false
		case "-p", "--print":
			return true
		}
	}
	return false
}

func readStartupTrust(harness, dir string) startupTrust {
	switch harness {
	case launch.ClaudeProvider:
		return claudeStartupTrust(dir)
	case launch.CodexProvider:
		return codexStartupTrust(dir)
	}
	return startupTrustUnknown
}

// codexStartupTrust reads the user config.toml the way the Codex TUI
// decides its startup trust screen (codex-cli 0.163
// tui/src/config_update.rs read_remote_project_trust): a [projects] entry
// for the directory or its git trust root with trust_level "trusted" asks
// nothing; no entry, or a saved "untrusted" one (a restricted dialog),
// asks. Outside a git checkout codex-cli 0.145 and 0.163 asked on every
// start in one folder and recorded nothing, and asked nothing in another;
// the decision there turns on project layers AMQ does not read, so trust
// there stays pending.
func codexStartupTrust(dir string) startupTrust {
	if codexlaunch.NearestGitAncestor(dir) == "" {
		return startupTrustPending
	}
	codexHome, err := codexHomeDir()
	if err != nil {
		return startupTrustUnknown
	}
	level, _, err := codexlaunch.ProjectTrust(codexHome, dir)
	switch {
	case err != nil:
		return startupTrustUnknown
	case level == "trusted":
		return startupTrustAccepted
	}
	return startupTrustPending
}

// claudeStartupTrust reads Claude Code's global config ($CLAUDE_CONFIG_DIR
// or the home directory, .claude.json). Trust of any ancestor covers dir; a
// linked worktree also inherits its main checkout's trust. Home and its
// ancestors read as trusted because Claude records no home trust that could
// release a hold. Unreadable trust stays unknown so an existing marker does
// not close on doubt.
func claudeStartupTrust(dir string) startupTrust {
	home, err := os.UserHomeDir()
	if err != nil {
		return startupTrustUnknown
	}
	dirKeys := codexlaunch.TrustKeys(dir)
	for _, start := range dirKeys {
		for _, homeKey := range codexlaunch.TrustKeys(home) {
			if claudePathAtOrAbove(start, homeKey) {
				return startupTrustAccepted
			}
		}
	}
	configDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	legacyDir := configDir
	if configDir == "" {
		configDir = home
		legacyDir = filepath.Join(home, ".claude")
	}
	// Only a non-empty legacy file in Claude's config folder can own trust.
	if info, err := os.Stat(filepath.Join(legacyDir, ".config.json")); err == nil {
		if info.Size() > 0 {
			return startupTrustUnknown
		}
	} else if !os.IsNotExist(err) {
		return startupTrustUnknown
	}
	for _, name := range [...]string{
		".claude-staging-oauth.json",
		".claude-local-oauth.json",
		".claude-custom-oauth.json",
	} {
		// Another settings file may own trust. Its presence proves nothing
		// about the dialog, so .claude.json must not create or release a hold.
		if _, err := os.Stat(filepath.Join(configDir, name)); !os.IsNotExist(err) {
			return startupTrustUnknown
		}
	}
	raw, err := os.ReadFile(filepath.Join(configDir, ".claude.json"))
	if err != nil {
		return startupTrustUnknown
	}
	var config struct {
		Projects map[string]struct {
			HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if json.Unmarshal(raw, &config) != nil {
		return startupTrustUnknown
	}
	starts := dirKeys
	if root := codexlaunch.GitTrustRoot(dir); root != "" {
		starts = append(starts, codexlaunch.TrustKeys(root)...)
	}
	for _, start := range starts {
		for path, project := range config.Projects {
			if project.HasTrustDialogAccepted && claudePathAtOrAbove(path, start) {
				return startupTrustAccepted
			}
		}
	}
	return startupTrustPending
}

// claudePathAtOrAbove reports whether ancestor is path or one of its parents.
// macOS folder trust ignores letter case.
func claudePathAtOrAbove(ancestor, path string) bool {
	if runtime.GOOS == "darwin" {
		ancestor, path = strings.ToLower(ancestor), strings.ToLower(path)
	}
	rel, err := filepath.Rel(ancestor, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// syncStartupDialogMarker assesses a manual launch's final harness args.
// With a dialog guard it writes a Startup hold for a possible prompt;
// without one it publishes no new marker and keeps the plain doorbell. A
// clear launch removes an older Startup marker. A plain agy launch also
// removes an older relay marker. recorded reports that coop exec recorded
// the identity of the Codex thread args resume. The caller owns the wake.
func syncStartupDialogMarker(root, handle, binaryPath string, args []string, recorded bool) error {
	return syncStartupDialogMarkerMode(root, handle, binaryPath, args, recorded, false)
}

// syncManagedStartupDialogMarker assesses a managed launch. An unguarded
// launch holds only when its provider has automatic release evidence.
func syncManagedStartupDialogMarker(root, handle, binaryPath string, args []string, recorded bool) error {
	return syncStartupDialogMarkerMode(root, handle, binaryPath, args, recorded, true)
}

func syncStartupDialogMarkerMode(root, handle, binaryPath string, args []string, recorded, managed bool) error {
	return syncStartupDialogMarkerModeGated(root, handle, binaryPath, args, recorded, managed, nil)
}

func syncStartupDialogMarkerModeGated(root, handle, binaryPath string, args []string, recorded, managed bool, gate func() error) error {
	guard := launchDialogGuard(binaryPath)
	marker, hold, err := decideStartupDialogMarker(binaryPath, args, recorded, guard != "" || managed, nil)
	if err != nil {
		return err
	}
	if managed && guard == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		if name, dir, trust := startupTrustDialog(binaryPath, args, wd); name != "" && trust != startupTrustAccepted && !hold &&
			(name != launch.ClaudeProvider || trust == startupTrustPending) {
			// Only positive pending evidence creates a no-hook Claude hold.
			marker = wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: name, Cwd: dir}
			hold = true
		}
	}
	if managed && guard == "" && startupBypassMayShowScreen(binaryPath, args) {
		if marker.Harness == "" {
			wd, err := os.Getwd()
			if err != nil {
				return err
			}
			facts, _ := harness.ForExecutable(binaryPath)
			marker = wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: facts.Name, Cwd: wd}
		}
		marker.Kind = "bypass"
		hold = true
	}
	provider := launch.ProviderForExecutable(binaryPath)
	if hold && provider == launch.CodexProvider {
		wd, wdErr := os.Getwd()
		if wdErr != nil {
			return wdErr
		}
		var available bool
		marker.RolloutEvidence, available = codexStartupEvidence(binaryPath, args, wd, recorded)
		if !available {
			marker, hold = wakeDialogMarker{}, false
		}
	} else if hold && managed && guard == "" &&
		(provider != launch.ClaudeProvider || marker.Kind != "") &&
		(provider != launch.PiProvider || !startupEvidenceAvailable(binaryPath, args, managed)) {
		// Claude records folder trust without a dialog hook. Other startup
		// screens, including Claude's bypass screen, have no release evidence.
		marker, hold = wakeDialogMarker{}, false
	}
	if hold && gate != nil {
		if err := gate(); err != nil {
			return err
		}
	}
	marker, err = bindStartupSignalMarker(marker, hold, binaryPath, args)
	if err != nil {
		return err
	}
	facts, _ := harness.ForExecutable(binaryPath)
	if facts.Name == harness.Agy {
		if err := removeHarnessDialogMarker(root, handle, harness.Agy, ""); err != nil {
			return err
		}
	}
	return publishStartupDialogMarker(root, handle, marker, hold, guard)
}

// startupBypassMayShowScreen reports a provider flag whose one-time acceptance
// screen has no pinned AMQ no-screen record. The flag is allowed; only the
// doorbell waits.
func startupBypassMayShowScreen(binaryPath string, args []string) bool {
	provider := launch.ProviderForExecutable(binaryPath)
	if provider == launch.PiProvider {
		// Pi has no bypass screen; startupTrustDialog covers trust.
		return false
	}
	contains, err := launch.ProviderArgsContainBypass(provider, args)
	return err != nil || contains
}

// removeHarnessDialogMarker removes the agent's marker when the harness
// name wrote it, and with event set only a marker opened at that event,
// under the marker lock.
func removeHarnessDialogMarker(root, handle, name, event string) error {
	agentDir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		return err
	}
	defer func() { _ = agentDir.Close() }()
	return agentDir.withFD(func(dirfd int) error {
		return removeWakeDialogMarkerIf(dirfd, agentDir, func(current []byte) bool {
			var marker wakeDialogMarker
			return json.Unmarshal(current, &marker) == nil && marker.Harness == name && (event == "" || marker.Event == event)
		})
	})
}

// launchDialogGuard is the harness whose AMQ dialog hook guards a launch of
// binaryPath (claude, codex or cursor), or "" for a plain doorbell.
func launchDialogGuard(binaryPath string) string {
	facts, _ := harness.ForExecutable(binaryPath)
	switch facts.Name {
	case harness.Claude, harness.Codex, harness.Cursor:
		if dialogGuardEnabled(facts.Name) {
			return facts.Name
		}
	}
	return ""
}

// codexLaunchDecision is a Codex seat's startup marker and backend for one
// launch.
type codexLaunchDecision struct {
	marker        wakeDialogMarker
	hold, decided bool
	// embeddedOnly keeps a seat that could run on the Codex daemon on its
	// own app-server for this launch: no daemon thread and no thread record.
	embeddedOnly bool
	// guard is "codex" when the Codex dialog guard is on, else "".
	guard string
	// resumeChoice is the last resume mode codexEffectiveResumeCwd read,
	// and resumeSource is where it came from. resumeArgs pins with it.
	resumeChoice, resumeSource string
	// wd is the launch directory of a resume or fork, or "" when coop exec
	// does not pin it.
	wd string
}

// Where a resume mode came from, as the coop exec stderr line names it.
const (
	codexResumeFromDaemon    = "the Codex daemon"
	codexResumeFromAppServer = "this seat's own app-server"
	codexResumeFromCd        = "the -C/--cd option"
	codexResumeFromNothing   = "no backend (none could be asked)"
)

// decideCodexResumeLaunch reads the resume mode of a Codex launch and, when
// decide is set, decides its startup marker and backend. The mode is asked
// of the daemon for a selected thread, else of the seat's own app-server.
func decideCodexResumeLaunch(binaryPath string, args, env []string, wd string, named coopNamedChoice, decide bool) (codexLaunchDecision, error) {
	choice, source, at := "unknown", codexResumeFromNothing, codexResumeOrForkAt(args)
	if at >= 0 {
		_, selected, unresolved := codexResumeSelection(args)
		choice, source = codexEffectiveResumeCwd(binaryPath, args, wd, selected && !unresolved)
	}
	decision := codexLaunchDecision{resumeChoice: choice, resumeSource: source}
	if decide {
		var err error
		if decision, err = decideCodexLaunch(binaryPath, args, env, wd, named, choice, source); err != nil {
			return codexLaunchDecision{}, err
		}
	}
	if at >= 0 {
		decision.wd = wd
	}
	return decision, nil
}

// resumeArgs pins a Codex resume or fork with the resume mode its backend
// read, and says on stderr which backend read it and whether it pinned.
func (d codexLaunchDecision) resumeArgs(binaryPath string, args []string, recorded bool) []string {
	if d.wd == "" {
		return args
	}
	pinned := pinCodexResumeLaunchDir(binaryPath, args, d.wd, recorded, d.resumeChoice)
	// The line names the pin, not the directory: such lines get pasted
	// into issues.
	result := "no pin"
	switch {
	case len(pinned) == len(args):
	case recorded:
		result = "pinned -C (launch directory)"
	default:
		result = `pinned -c tui.resume_cwd="current"`
	}
	_ = writeStderr("codex resume: tui.resume_cwd from %s is %s; %s\n", d.resumeSource, cmp.Or(d.resumeChoice, "unset"), result)
	return pinned
}

// decideCodexLaunch decides a Codex seat's startup marker before naming and
// recording. A seat on the daemon runs its hooks in the daemon, where no
// prompt hook proves this launch left its startup screens. So a seat whose
// screen may show runs its own app-server for this launch, with the
// identity overrides, no daemon thread and no thread record, and its own
// children run the dialog hook (startupPromptOfLaunch). A seat stays on the
// daemon only when no screen can show. Without the Codex dialog guard the
// seat stays on the daemon and gets no marker.
func decideCodexLaunch(binaryPath string, args, env []string, wd string, named coopNamedChoice, resumeChoice, resumeSource string) (codexLaunchDecision, error) {
	decision := codexLaunchDecision{guard: launchDialogGuard(binaryPath), resumeChoice: resumeChoice, resumeSource: resumeSource}
	var err error
	if decision.guard == "" {
		decision.decided = true
		return decision, nil
	}
	_, selected, unresolved := codexResumeSelection(args)
	facts, _ := harness.ForExecutable(binaryPath)
	daemonCandidate := selected && !unresolved ||
		named.enabled && facts.Naming == harness.NamingTUI && !agentArgsPreventAutoName(facts, args)
	if daemonCandidate {
		daemonArgs := pinCodexResumeLaunchDir(binaryPath, args, wd, true, resumeChoice)
		if decision.marker, decision.hold, err = decideStartupDialogMarker(binaryPath, daemonArgs, true, true, codexPinnedChoice(args, daemonArgs, resumeChoice)); err != nil {
			return codexLaunchDecision{}, err
		}
		if !decision.hold {
			decision.decided = true
			return decision, nil
		}
	}
	if codexResumeOrForkAt(args) >= 0 && resumeSource != codexResumeFromAppServer {
		// This seat now runs its own app-server, so ask it unless it
		// already answered. The daemon may have answered, or no backend
		// could be asked (no feature list or login status). This path sets
		// embeddedOnly for any daemon candidate, so a seat on the daemon
		// never gets this answer.
		decision.resumeChoice, decision.resumeSource = codexEffectiveResumeCwd(binaryPath, args, wd, false)
	}
	pinned := pinCodexResumeLaunchDir(binaryPath, args, wd, false, decision.resumeChoice)
	embeddedArgs := pinCodexShellIdentity(binaryPath, pinned, env, false)
	// SHORTCUT: the full probe in startupDialogMarkerFor starts the
	// app-server once more after the resume read. Reuse the resume read's
	// probe if those starts slow launches.
	if decision.marker, decision.hold, err = decideStartupDialogMarker(binaryPath, embeddedArgs, false, true, codexPinnedChoice(args, pinned, decision.resumeChoice)); err != nil {
		return codexLaunchDecision{}, err
	}
	if decision.hold {
		var available bool
		decision.marker.RolloutEvidence, available = codexStartupEvidence(binaryPath, embeddedArgs, wd, false)
		if !available {
			decision.marker, decision.hold = wakeDialogMarker{}, false
		}
	}
	decision.decided, decision.embeddedOnly = true, daemonCandidate
	return decision, nil
}

// codexPinnedChoice is the resume mode of pinned, which is args with the
// resume pin for choice, if any, or nil when it must be read again. The pin
// makes the mode "current" unless a later -c sets the whole tui table:
// Codex applies -c values in order, and that table replaces the pin.
func codexPinnedChoice(args, pinned []string, choice string) *string {
	if len(pinned) > len(args) {
		for _, v := range codexConfigOverrides(args) {
			if key, _, _ := strings.Cut(v, "="); strings.TrimSpace(key) == "tui" {
				return nil // the table replaces the pin: read the mode again
			}
		}
		choice = "current"
	}
	return &choice
}

// decideStartupDialogMarker is the Startup marker decision of
// syncStartupDialogMarker, without publishing it. Only a launch whose
// dialog guard is on gets a marker: its hook is what releases it.
func decideStartupDialogMarker(binaryPath string, args []string, recorded, guarded bool, resumeChoice *string) (wakeDialogMarker, bool, error) {
	if !guarded {
		return wakeDialogMarker{}, false, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return wakeDialogMarker{}, false, err
	}
	marker, hold := startupDialogMarkerFor(binaryPath, args, wd, recorded, resumeChoice)
	if hold && marker.Harness == launch.CodexProvider {
		// coop exec execs Codex in this process, so its pid and start time
		// name the launch whose prompt hook may release the marker.
		if holder, err := launch.HolderOf(os.Getpid()); err == nil {
			marker.Launch = &holder
		}
	}
	return marker, hold, nil
}

func startupCloseArgs(root, handle string, marker wakeDialogMarker) []string {
	return []string{"--me", handle, "--root", root, "--opened-at", marker.OpenedAt, "--kind=" + marker.Kind, "close-startup"}
}

func startupCloseCommand(root, handle string, marker wakeDialogMarker) string {
	var command strings.Builder
	command.WriteString("amq wake dialog")
	for _, arg := range startupCloseArgs(root, handle, marker) {
		command.WriteByte(' ')
		command.WriteString(shellQuote(arg))
	}
	return command.String()
}

// publishStartupDialogMarker publishes a decided Startup marker and says on
// stderr which doorbell the launch gets: "dialog guard: plain" (text and
// Enter, held for a dialog only if a Grok relay reads a prompt status), or
// "dialog guard: proper (<harness>)" when guard names the harness whose
// dialog hook or relay holds it, then the seat's delivery line.
func publishStartupDialogMarker(root, handle string, marker wakeDialogMarker, hold bool, guard string) error {
	if hold && marker.OpenedAt == "" {
		marker.OpenedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if err := syncStartupDialogMarkerState(root, handle, marker, hold); err != nil {
		return err
	}
	if hold {
		release := "provider evidence or provider exit"
		if startupEvidenceFallbackEligible(marker) {
			release = "provider evidence, provider exit, or the 120-second evidence fallback"
		}
		_ = writeStderr("startup: %s starts with its doorbell held; %s releases it; exact close: %s\n", handle, release, startupCloseCommand(root, handle, marker))
	}
	if guard == "" {
		_ = writeStderr("dialog guard: plain\n")
	} else {
		_ = writeStderr("dialog guard: proper (%s)\n", guard)
	}
	_ = writeStderr("input guard: %s\n", startupInputGuard(root, handle))
	writeSeatDeliveryLine(root, handle)
	return nil
}

// writeSeatDeliveryLine prints the delivery line of a seat, with or without
// a wake of this launch. An attended seat (its settings files) gets one
// line for every harness: no doorbell is typed, mail shows as a notice. A
// seat that is not attended gets the hook doorbell line only where the
// seat's doorbell read admits the hook: no live wake and hook_doorbell on,
// or a live wake that published the hook channel. Neither line predicts
// what the hooks will deliver — that is the hooks' own state at each
// prompt.
func writeSeatDeliveryLine(root, handle string) {
	if settings, _ := coopWaitSettings(root, handle, wakeSettingsLayers{}); settings.attended {
		_ = writeStderr("delivery: attended (no doorbell is typed; mail shows as a notice)\n")
	} else if readSeatDoorbell(root, handle).optIn {
		_ = writeStderr("delivery: hook doorbell (the harness's hook rings; the wake types only when no hook waits)\n")
	}
}

// syncStartupDialogMarkerState publishes the decided hold through the
// caller's existing agent directory.
func syncStartupDialogMarkerState(root, handle string, marker wakeDialogMarker, hold bool) error {
	agentDir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		return err
	}
	defer func() { _ = agentDir.Close() }()
	return agentDir.withFD(func(dirfd int) error {
		if !hold {
			return removeWakeDialogMarkerIf(dirfd, agentDir, func(current []byte) bool {
				var marker wakeDialogMarker
				return json.Unmarshal(current, &marker) == nil && marker.Event == wakeDialogStartupEvent
			})
		}
		if marker.OpenedAt == "" {
			marker.OpenedAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
		raw, err := json.Marshal(marker)
		if err != nil {
			return err
		}
		return replaceStartupDialogMarkerAt(dirfd, agentDir, append(raw, '\n'))
	})
}

// startupDialogMarkerFor returns the Startup marker a harness started as
// binaryPath with args in wd needs, and whether it needs one. resumeChoice
// is the resume mode already read for a Codex resume or fork, or nil to
// read it here.
func startupDialogMarkerFor(binaryPath string, args []string, wd string, recorded bool, resumeChoice *string) (wakeDialogMarker, bool) {
	harness, dir, trust := startupTrustDialog(binaryPath, args, wd)
	if harness != launch.CodexProvider {
		return startupDialogMarkerDecision(harness, dir, trust, true)
	}
	// The trust and hooks evidence below is for the launch directory. A
	// resume in the thread's own directory ("session") has none, a mode AMQ
	// cannot read may still ask which directory to use, and arguments AMQ
	// cannot parse may be a resume or fork.
	at, known := codexResumeOrFork(args)
	choice := "current"
	if known && at >= 0 && resumeChoice != nil {
		choice = *resumeChoice
	} else if known && at >= 0 {
		choice, _ = codexEffectiveResumeCwd(binaryPath, args, wd, recorded)
	}
	if !known || choice != "current" {
		return wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: harness, Cwd: dir, Kind: wakeStartupKindResumeDir}, true
	}
	installed, known := codexInstalledVersion(binaryPath)
	cacheRuledOut := codexUpdatePromptRuledOut(installed, known)
	// Releases with the cache rule that predate hook review keep the trust
	// and version cache decision.
	if known && codexUpdateCacheRuleApplies(installed) && codexVersionNewer(codexHookReviewSince, installed) {
		return startupDialogMarkerDecision(harness, dir, trust, cacheRuledOut)
	}
	// Any other release may review hooks after its trust screen. It starts
	// clear only when Codex records that it trusts the directory, its
	// hooks/list shows no hook to review, and the update prompt is ruled
	// out: by the version cache of a verified release, or by an effective
	// check_for_update_on_startup of false that no requirement pins on
	// (tui/src/updates.rs:28 and :153 at rust-v0.164.0: the prompt needs
	// that setting in effect).
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: harness, Cwd: dir, Kind: wakeStartupKindUpdate}
	if trust != startupTrustAccepted {
		// The legacy empty kind names folder trust. Update and hook-review
		// advice cannot tell the owner how to answer that screen.
		marker.Kind = ""
		return marker, true
	}
	// Codex asks hooks/list for its config.cwd, which starts from the
	// physical working directory, and project hooks are keyed by that
	// spelling; a directory that cannot be resolved proves nothing.
	var probe codexStartupProbe
	if physical, ok := codexPhysicalLaunchDir(args, wd); ok {
		probe = probeCodexStartup(binaryPath, args, wd, physical, recorded)
	}
	if !cacheRuledOut && (!probe.updateCheckOff || !probe.requirementsClear) {
		return marker, true
	}
	if !probe.hooksClear {
		marker.Kind = wakeStartupKindReview
		return marker, true
	}
	return wakeDialogMarker{}, false
}

// pinCodexResumeLaunchDir keeps a Codex resume or fork launch in its
// launch directory without the directory prompt, when choice (the
// effective tui.resume_cwd, codexEffectiveResumeCwd) is proven unset.
// Codex asks which directory to resume in only when the resume mode is
// unset and the thread's recorded cwd differs from the launch directory
// (resolve_cwd_for_resume_or_fork, tui/src/session_resume.rs:84-141 at
// rust-v0.164.0), and Enter picks a directory. A mode of current skips the
// prompt and keeps the launch directory (session_resume.rs:35-43;
// tui.resume_cwd, config/src/types.rs:114-122 and 995-998). A seat that
// runs its own app-server gets -c tui.resume_cwd="current", as it gets
// check_for_update_on_startup=false. A recorded seat stays on the Codex
// daemon, where any -c override other than a feature boolean would make
// its TUI run its own app-server (config_exclusion,
// tui/src/daemon_startup.rs:89-113), so it gets -C <wd>, which makes the
// mode current too. A set or unknown choice keeps the args.
func pinCodexResumeLaunchDir(binaryPath string, args []string, wd string, recorded bool, choice string) []string {
	if at, known := codexResumeOrFork(args); launch.ProviderForExecutable(binaryPath) != launch.CodexProvider ||
		codexArgsHaveRemote(args) || !known || at < 0 || choice != "" {
		return args
	}
	if recorded {
		return append([]string{"-C", wd}, args...)
	}
	return append([]string{"-c", `tui.resume_cwd="current"`}, args...)
}

// codexEffectiveResumeCwd is the resume directory mode a Codex launch runs
// with: "current" for -C/--cd, and otherwise the effective tui.resume_cwd
// from the launch-time probe's config/read ("" when unset). That probe runs
// with the seat's whole -c, --enable and --disable sequence, which Codex
// applies in order, the last one winning (config/src/overrides.rs:9-13 and
// 31-65 at rust-v0.164.0), and merges system, user and trusted project
// layers. A probe that cannot run or answer, as for a --profile seat,
// gives "unknown". source is the codexResumeFrom value for the answer.
func codexEffectiveResumeCwd(binaryPath string, args []string, wd string, recorded bool) (choice, source string) {
	if codexArgsHaveCd(args) {
		return "current", codexResumeFromCd
	}
	physical, ok := codexPhysicalLaunchDir(args, wd)
	if !ok {
		return "unknown", codexResumeFromNothing
	}
	ctx, cancel := context.WithTimeout(context.Background(), codexHooksProbeTimeout)
	defer cancel()
	plan, ok := planCodexStartupProbe(ctx, binaryPath, args, wd, physical, recorded)
	if !ok {
		return "unknown", codexResumeFromNothing
	}
	source = codexResumeFromAppServer
	if plan.Daemon {
		source = codexResumeFromDaemon
	}
	if probe := runCodexStartupProbe(ctx, plan); probe.configRead {
		return probe.resumeCwd, source
	}
	return "unknown", source
}

// codexArgsHaveCd reports a -C/--cd before the prompt, also the attached
// -CDIR, which makes Codex's resume mode current whatever the configuration
// says (effective_resume_cwd_mode, tui/src/session_resume.rs:35-43).
func codexArgsHaveCd(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if flag, _, _ := strings.Cut(arg, "="); flag == "--cd" || strings.HasPrefix(arg, "-C") {
			return true
		}
	}
	return false
}

// codexNonInteractiveSubcommands are the Codex subcommands that run no
// interactive TUI, so they never ask "Continue anyway?" in a dumb terminal
// (cli/src/main.rs Subcommand at rust-v0.164.0; only the bare TUI, agents,
// resume and fork reach run_interactive_tui). cloud runs its own TUI and is
// not listed.
var codexNonInteractiveSubcommands = map[string]bool{
	"exec": true, "e": true, "review": true, "login": true, "logout": true, "mcp": true,
	"plugin": true, "app-server": true, "remote-control": true, "app": true, "completion": true,
	"update": true, "doctor": true, "sandbox": true, "debug": true, "execpolicy": true,
	"apply": true, "a": true, "queue": true, "archive": true, "delete": true, "unarchive": true,
	"migrate-rollouts": true, "migrate-nfs-db": true, "responses-api-proxy": true,
	"stdio-to-uds": true, "exec-server": true, "features": true, "tcp-tunnel": true, "help": true,
}

// codexArgsNonInteractive reports a Codex launch AMQ positively identifies
// as running no interactive TUI: help or version, or a subcommand in
// codexNonInteractiveSubcommands after options AMQ knows. An unknown option
// (for example -i) or a prompt leaves it interactive.
func codexArgsNonInteractive(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return false
		case arg == "-h" || arg == "--help" || arg == "-V" || arg == "--version":
			return true
		case !strings.HasPrefix(arg, "-"):
			return codexNonInteractiveSubcommands[arg]
		}
		flag, _, inline := strings.Cut(arg, "=")
		switch {
		case (codexFlagOptions[flag] || codexEmbeddedFlags[flag]) && !inline:
		case codexValueOptions[flag]:
			if !inline {
				i++
			}
		default:
			return false
		}
	}
	return false
}

// codexResumeOrFork reads a Codex launch's grammar up to its first
// positional: at is the index of a resume or fork subcommand, or -1. known
// is false for arguments AMQ cannot classify (an option it does not know),
// which may still be a resume or fork. -i/--image takes one or more values,
// up to the next option, as Codex's num_args(1..) does
// (utils/cli/src/shared_options.rs at rust-v0.164.0).
func codexResumeOrFork(args []string) (at int, known bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return -1, true
		}
		if !strings.HasPrefix(arg, "-") {
			if arg == "resume" || arg == "fork" {
				return i, true
			}
			return -1, true
		}
		flag, _, inline := strings.Cut(arg, "=")
		switch {
		case flag == "-i" || flag == "--image":
			if !inline && (i+1 >= len(args) || strings.HasPrefix(args[i+1], "-")) {
				return -1, false
			}
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
		case (codexFlagOptions[flag] || codexEmbeddedFlags[flag]) && !inline:
		case codexValueOptions[flag]:
			if !inline {
				i++
			}
		default:
			return -1, false
		}
	}
	return -1, true
}

// codexResumeOrForkAt is the index of a Codex launch's resume or fork
// subcommand, or -1 when it is not one or AMQ cannot tell.
func codexResumeOrForkAt(args []string) int {
	at, _ := codexResumeOrFork(args)
	return at
}

// codexForkOptionsUnread reports a fork with an option after fork that AMQ
// cannot read. Such an option, like an attached -C or -p, or an option AMQ
// does not know such as --worktree, may change where Codex opens, so no
// probe can answer for the launch. The fork options AMQ reads are its
// --last and --all (codex fork --help at codex-cli 0.179, which has no
// --include-non-interactive), the options Codex takes before a subcommand,
// -i/--image with its files, and the attached values of -c, -m, -a, -s and
// -i. After "--" comes the prompt.
func codexForkOptionsUnread(args []string) bool {
	at := codexResumeOrForkAt(args)
	if at < 0 || args[at] != "fork" {
		return false
	}
	for i := at + 1; i < len(args) && args[i] != "--"; i++ {
		flag, _, inline := strings.Cut(args[i], "=")
		switch {
		case !strings.HasPrefix(args[i], "-"), args[i] == "--last", args[i] == "--all":
		case flag == "-i" || flag == "--image":
			// Takes files only; the words after it do not start with "-".
		case len(args[i]) > 2 && strings.IndexByte("cmasi", args[i][1]) >= 0:
			// An attached value of -c, -m, -a, -s or -i.
		case codexFlagOptions[flag] || codexEmbeddedFlags[flag]:
		case codexValueOptions[flag] && (inline || i+1 < len(args)):
			if !inline {
				i++
			}
		default:
			return true
		}
	}
	return false
}

// codexTerminalDumbIn reports whether Codex reads the terminal of the
// environment lookup reads as dumb and so asks "Continue anyway? [y/N]"
// before its TUI starts (cli/src/main.rs:2518-2533 at rust-v0.164.0), where
// the doorbell's Enter answers No and no record shows the answer:
// TERM_PROGRAM (other than tmux) names dumb, or none of the terminal
// variables Codex checks before TERM is set and TERM is dumb
// (terminal-detection/src/lib.rs:254-330 at rust-v0.164.0).
func codexTerminalDumbIn(lookup func(string) (string, bool)) bool {
	get := func(key string) string { value, _ := lookup(key); return strings.TrimSpace(value) }
	if program := get("TERM_PROGRAM"); program != "" && !strings.EqualFold(program, "tmux") {
		return strings.EqualFold(program, "dumb")
	}
	if get("GHOSTTY_RESOURCES_DIR") != "" {
		return false
	}
	for _, key := range codexTerminalDetectionKeys {
		if _, set := lookup(key); set {
			return false
		}
	}
	return get("TERM") == "dumb"
}

// codexTerminalDetectionKeys are the variables whose presence Codex reads
// as a known terminal before it looks at TERM.
var codexTerminalDetectionKeys = []string{"WEZTERM_VERSION", "ITERM_SESSION_ID", "ITERM_PROFILE", "ITERM_PROFILE_NAME", "KITTY_WINDOW_ID",
	"ALACRITTY_SOCKET", "KONSOLE_VERSION", "GNOME_TERMINAL_SCREEN", "VTE_VERSION", "WT_SESSION"}

// codexDumbTerminalRefusal refuses a Codex launch with args whose terminal,
// read through lookup, Codex reads as dumb, unless the launch runs no
// interactive TUI (codexArgsNonInteractive).
func codexDumbTerminalRefusal(args []string, lookup func(string) (string, bool)) error {
	if codexArgsNonInteractive(args) || !codexTerminalDumbIn(lookup) {
		return nil
	}
	return UsageError("interactive Codex reads this terminal as dumb (TERM=dumb) and asks \"Continue anyway? [y/N]\" first, which a doorbell would answer; set TERM to your terminal's type (for example TERM=xterm-256color) and run again")
}

// managedCodexDumbTerminalRefusal applies codexDumbTerminalRefusal to a
// managed launch: the ticket's provider and target arguments, with its
// environment overlay over this process's environment.
func managedCodexDumbTerminalRefusal(ticket *launch.ExecutionTicket) error {
	if ticket == nil || ticket.Provider != launch.CodexProvider {
		return nil
	}
	index := 0
	if ticket.Wrapper != nil {
		index = len(ticket.Wrapper.Args) + 1
	}
	var args []string
	if index < len(ticket.TargetArgv) {
		args = ticket.TargetArgv[index+1:]
	}
	lookup := func(key string) (string, bool) {
		if value, ok := ticket.TargetEnv[key]; ok {
			return value, true
		}
		return os.LookupEnv(key)
	}
	return codexDumbTerminalRefusal(args, lookup)
}

// codexPhysicalLaunchDir is the cwd a Codex TUI started with args in wd
// sends to hooks/list, spelled as Codex spells it
// (tui/src/startup_orchestration.rs:278-282 and lib.rs:948-962
// config_cwd_for_app_server_target at rust-v0.164.0): without -C/--cd the
// process's physical working directory (wd with symlinks resolved); with
// one, its value joined to that directory and canonicalized as
// codexCanonicalizePreservingSymlinks does.
func codexPhysicalLaunchDir(args []string, wd string) (string, bool) {
	real, err := filepath.EvalSymlinks(wd)
	if err != nil {
		return "", false
	}
	return codexCanonicalizePreservingSymlinks(codexLaunchDir(args, real))
}

// codexCanonicalizePreservingSymlinks ports Codex's
// canonicalize_existing_preserving_symlinks
// (utils/absolute-path/src/lib.rs:210-227 at rust-v0.164.0): the realpath
// of logical, except that logical stays as spelled when the realpath
// differs and logical or an ancestor is a symlink that has a grandparent.
// A top-level symlink such as macOS /tmp therefore reads as its realpath.
// A path that cannot be resolved fails, as it does for Codex.
func codexCanonicalizePreservingSymlinks(logical string) (string, bool) {
	logical = filepath.Clean(logical)
	canonical, err := filepath.EvalSymlinks(logical)
	if err != nil {
		return "", false
	}
	if canonical == logical {
		return canonical, true
	}
	for ancestor := logical; ; ancestor = filepath.Dir(ancestor) {
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return canonical, true
		}
		if info, err := os.Lstat(ancestor); err == nil && info.Mode()&os.ModeSymlink != 0 && filepath.Dir(parent) != parent {
			return logical, true
		}
	}
}

// startupDialogMarkerDecision keeps trust and update evidence independent.
// A trust decision cannot release a possible update prompt.
func startupDialogMarkerDecision(harness, dir string, trust startupTrust, updateRuledOut bool) (wakeDialogMarker, bool) {
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: harness, Cwd: dir}
	if harness == "" {
		return wakeDialogMarker{}, false
	}
	// A possible Codex update prompt takes its own kind, for the notice;
	// every Codex marker releases only through its launch's prompt hook.
	if harness == launch.CodexProvider && !updateRuledOut {
		marker.Kind = wakeStartupKindUpdate
		return marker, true
	}
	return marker, trust == startupTrustPending
}

// startupDialogClosed reports whether marker is a Claude Code Startup trust
// marker whose harness now records that it trusts the directory. A Codex
// Startup marker never closes on a record: the trust record is shared by
// every terminal, and another terminal's answer does not close this one's
// screen, so only a prompt hook of its launch releases it. A record that
// cannot be read or does not decide keeps the marker open. Other harnesses,
// non-trust kinds, and malformed markers do not close here. cache keeps the
// last answer while the harness's trust file
// is unchanged, so a held wake does not reparse it on every recheck.
func startupDialogClosed(raw []byte, cache *startupDialogCache) bool {
	var marker wakeDialogMarker
	if json.Unmarshal(raw, &marker) != nil || marker.Event != wakeDialogStartupEvent || marker.Kind != "" ||
		marker.Harness != launch.ClaudeProvider || !filepath.IsAbs(marker.Cwd) {
		return false
	}
	stamp := startupTrustFileStamp(marker.Harness)
	if cache.valid && cache.harness == marker.Harness && cache.cwd == marker.Cwd && cache.stamp == stamp {
		return cache.closed
	}
	closed := readStartupTrust(marker.Harness, marker.Cwd) == startupTrustAccepted
	*cache = startupDialogCache{valid: true, harness: marker.Harness, cwd: marker.Cwd, stamp: stamp, closed: closed}
	return closed
}

type startupDialogCache struct {
	valid        bool
	harness, cwd string
	stamp        string
	closed       bool
}

// startupTrustFileStamp identifies the current version of the file where
// harness records trust: its path, size and mtime, or "" if unreadable.
func startupTrustFileStamp(harness string) string {
	var path string
	switch harness {
	case launch.ClaudeProvider:
		configDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
		if configDir == "" {
			configDir, _ = os.UserHomeDir()
		}
		path = filepath.Join(configDir, ".claude.json")
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s\x00%d\x00%d", path, info.ModTime().UnixNano(), info.Size())
}

// codexStartupHoldHint reports a Codex Startup marker for handle that still
// holds input. Without a
// Codex record of the answer the hold releases only through the Codex
// dialog hook at the session's first turn; while it holds, the wake shows
// the held-doorbell notice.
func codexStartupHoldHint(root, handle string) (opsHint, bool) {
	hold := inspectWakeHolds(root, handle, time.Now(), recipientHoldView).startup
	if hold == nil || hold.Harness != launch.CodexProvider {
		return opsHint{}, false
	}
	return opsHint{
		Code:    "codex_trust_hold",
		Status:  "warn",
		Message: fmt.Sprintf("%s's doorbell is held: %s", handle, hold.Release),
	}, true
}

// codexStartupHookRelease says how the Codex dialog hook releases a
// Startup hold. coop exec writes the marker only while that hook is
// installed and trusted.
const codexStartupHookRelease = "the Codex dialog hook releases it at the first prompt typed in that Codex session"
const codexStartupRolloutRelease = "the launch-owned rollout releases it at session_meta or a later root turn"

// codexStartupHoldRelease says why a Codex Startup marker holds the
// doorbell, what releases it, and the remedy.
func codexStartupHoldRelease(marker wakeDialogMarker) string {
	hook := codexStartupHookRelease
	if marker.RolloutEvidence {
		hook = codexStartupRolloutRelease
	}
	switch marker.Kind {
	case wakeStartupKindResumeDir:
		return "Codex resumes the thread in its own directory or may ask which directory to use (tui.resume_cwd is session or cannot be read), where a trust, hook review or directory screen can show; " + hook
	case wakeStartupKindReview:
		return fmt.Sprintf("Codex may ask whether to trust %s or to review new or changed hooks, and a trust record does not show that the hook review closed; %s", marker.Cwd, hook)
	case wakeStartupKindUpdate:
		return "Codex may show its update prompt, whose default choice runs the upgrade; " + hook +
			"; setting " + codexUpdateCheckKey + " = false in $CODEX_HOME/config.toml (default ~/.codex/config.toml) prevents ordinary update prompts; it does not release this open hold, and a later launch starts without one only when Codex reports the check off and no requirement turns it on"
	case "":
		outsideGit := ""
		if codexlaunch.NearestGitAncestor(marker.Cwd) == "" {
			outsideGit = ", outside a git checkout, where AMQ cannot read Codex's decision"
		}
		return fmt.Sprintf("Codex may ask whether to trust %s%s. An update prompt (its default choice runs the upgrade) can show before it, and a hook review after it. Answer them, trust the folder, then send the first prompt (for example resume with a prompt). %s", marker.Cwd, outsideGit, hook)
	}
	return fmt.Sprintf("Codex asks whether to trust %s; %s", marker.Cwd, hook)
}

// envWakeStartupHold names the descriptor of a coop wake's startup hold:
// the read end of a pipe whose write end coop exec keeps until it has
// installed or cleared the Startup marker. Until the pipe reports EOF the
// wake treats a dialog as open and types nothing. coop exec's exit or exec
// closes the write end too (close-on-exec), so the hold never outlives it.
const envWakeStartupHold = "AMQ_WAKE_STARTUP_HOLD_FD"

// attachWakeStartupHold passes a startup hold pipe to cmd. hold is the end
// coop exec closes to release it; childEnd is closed once cmd started.
func attachWakeStartupHold(cmd *exec.Cmd) (hold, childEnd *os.File, err error) {
	childEnd, hold, err = os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	childFD := 3 + len(cmd.ExtraFiles)
	cmd.ExtraFiles = append(cmd.ExtraFiles, childEnd)
	cmd.Env = setEnvVar(unsetEnvVar(cmd.Env, envWakeStartupHold), envWakeStartupHold, strconv.Itoa(childFD))
	return hold, childEnd, nil
}

// wakeStartupHoldFromEnv adopts the startup hold coop exec passed, if any.
// released is closed once coop exec releases it.
func wakeStartupHoldFromEnv() (released <-chan struct{}, err error) {
	raw, present := os.LookupEnv(envWakeStartupHold)
	if !present {
		return nil, nil
	}
	if err := os.Unsetenv(envWakeStartupHold); err != nil {
		return nil, fmt.Errorf("clear %s after ingestion: %w", envWakeStartupHold, err)
	}
	fd, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || fd < 3 {
		return nil, fmt.Errorf("%s is invalid", envWakeStartupHold)
	}
	unix.CloseOnExec(fd)
	file := os.NewFile(uintptr(fd), "amq-wake-startup-hold")
	if file == nil {
		return nil, fmt.Errorf("%s fd is unavailable", envWakeStartupHold)
	}
	// The descriptor stays open for the life of the process, so a restart
	// can hand it to its successor (carryWakeStartupHold).
	wakeStartupHoldFile = file
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, file)
	}()
	return done, nil
}

// wakeStartupHoldFile is the adopted startup hold, kept referenced so its
// descriptor is never closed or reused while the process runs.
var wakeStartupHoldFile *os.File

// carryWakeStartupHold passes this wake's startup hold to the successor a
// wake restart or self-upgrade execs, so a restart during the trust dialog
// keeps holding input. A hold coop exec already released reads EOF at once
// in the successor. It returns env unchanged when this wake has no hold.
func carryWakeStartupHold(env []string) []string {
	if wakeStartupHoldFile == nil {
		return env
	}
	fd := wakeStartupHoldFile.Fd()
	flags, err := unix.FcntlInt(fd, unix.F_GETFD, 0)
	if err != nil {
		return env
	}
	if _, err := unix.FcntlInt(fd, unix.F_SETFD, flags&^unix.FD_CLOEXEC); err != nil {
		return env
	}
	return setEnvVar(unsetEnvVar(env, envWakeStartupHold), envWakeStartupHold, strconv.Itoa(int(fd)))
}

// withWakeStartupHold reads every dialog as open until released is closed.
func withWakeStartupHold(source func(time.Time) (wakeDialogState, error), released <-chan struct{}) func(time.Time) (wakeDialogState, error) {
	if released == nil {
		return source
	}
	return func(now time.Time) (wakeDialogState, error) {
		select {
		case <-released:
			return source(now)
		default:
			return wakeDialogOpen, nil
		}
	}
}

// describeWakeStartupHold preserves the legacy startup_hold wire object.
func describeWakeStartupHold(root, handle string, marker wakeDialogMarker, modTime, now time.Time) *wakeStartupHoldStatus {
	fallback := startupEvidenceFallbackEligible(marker)
	held := "input stays held, and the wake shows the held-doorbell notice at once"
	if fallback {
		held = "input stays held until provider evidence, provider exit, or the 120-second evidence fallback"
	}
	var release string
	switch {
	case marker.Harness == launch.CodexProvider:
		release = codexStartupHoldRelease(marker) + "; " + held
	case marker.Kind == claudeNativeStartupKind:
		release = "the doorbell rings once the launched Claude Code session's own SessionStart or prompt hook acknowledges it; a trust record does not release it; " + held
	case marker.Harness == "cursor":
		release = "the doorbell rings once Cursor's sessionStart hook runs, a prompt is submitted there, or the session ends; " + held
	default:
		name := marker.Harness
		if name == "" {
			name = "the harness"
		}
		release = fmt.Sprintf("the doorbell rings once %s records that it trusts the directory, or when its SessionStart dialog hook runs; %s", name, held)
	}
	// The wake measures the hold from the marker file's mtime. Use that same
	// instant for both the opening timestamp and the elapsed time.
	hold := &wakeStartupHoldStatus{
		Harness: marker.Harness, Dir: marker.Cwd, OpenedAt: modTime.UTC().Format(time.RFC3339Nano),
		AgeSeconds: int64(now.Sub(modTime).Seconds()), Release: release,
	}
	if fallback && now.Sub(modTime) >= startupEvidenceFallback {
		hold.senderWarning = hold.summary(handle) + "; startup evidence is missing; its owner wake should have released it after 120 seconds. Its owner can see how to recover it: amq wake check --me " + handle
		action := "If it is still present after provider exit or the fallback, run " + startupCloseCommand(root, handle, marker) + " to close it."
		hold.Remedy = hold.summary(handle) + ". Startup evidence is missing. The owner wake should have released it after 120 seconds and removed the launch-local signal files. " + action + " To read its mail now: " + wakeDrainRemedy(root, handle).String()
	} else if !fallback && now.Sub(modTime) >= wakeDialogQuietHold {
		hold.senderWarning = hold.summary(handle) + "; no doorbell rings until it does. Its owner can see how to recover it: amq wake check --me " + handle
		action := "Check its startup integration and restart the seat using its original launch and conversation resume arguments."
		switch marker.Harness {
		case harness.Claude, harness.Codex, harness.Cursor:
			action = "Run amq wake install-dialog-hook --harness " + marker.Harness + " to install the hooks."
			if marker.Harness == harness.Codex {
				action += " Trust the installed AMQ hooks in /hooks."
			}
			where := "this session"
			if session := resolveSessionName(root); validateSessionName(session) == nil {
				where = "session " + session
			}
			action += " Restart the seat in " + where + " using its original amq coop exec command and the resume arguments for its conversation."
		}
		hold.Remedy = hold.summary(handle) + ". Look at its terminal and answer the prompt if one is open. If the terminal is ready, its startup hooks may not be reaching AMQ. " + action + " To read its mail now: " + wakeDrainRemedy(root, handle).String()
	}
	return hold
}
