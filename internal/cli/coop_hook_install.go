package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/seatstatus"
)

const (
	// coopHookMarker starts every co-op hook command; uninstall and doctor
	// find AMQ's entries by it.
	coopHookMarker = seatstatus.CoopHookMarker
	// coopSessionStartSources skips fork: a fork keeps its parent's context.
	coopSessionStartSources = "startup|resume|clear|compact"
)

// shellQuote quotes s as one word for sh.
func shellQuote(s string) string { return hookfile.ShellQuote(s) }

var coopHookEvents = []string{"SessionStart", "PreCompact", "Stop", "UserPromptSubmit"}

// codexCoopWaitEvents are the events that arm the Codex wait hook.
var codexCoopWaitEvents = []string{"SessionStart", "Stop"}

// codexCoopPromptEvent is the event of the Codex prompt hook.
const codexCoopPromptEvent = "UserPromptSubmit"

// codexCoopHookEvents are the events amq coop install-hooks wires for Codex.
var codexCoopHookEvents = []string{"SessionStart", "Stop", codexCoopPromptEvent}

// coopHookCommand is the shell command one co-op hook runs. The gate runs
// in the harness shell, so a session that does not take part starts no
// amq: a participant has AM_ME (amq coop exec set it) or a binding file in
// store (amq coop join wrote it) named by its Claude session id or by the
// id of the chat a host application runs it for. The gate only keeps other
// sessions from starting amq; amq decides which binding is the session's. On SessionStart
// exec replaces that shell with amq: exit 2 from an older amq there only
// shows a notice. On Stop exit 2 blocks the stop, and an older amq at this
// path would exit 2 on the unknown subcommand, so the shell stays to turn
// that into exit 0 with || true.
//
// The waiter rings with its own exit code, and the shell turns only that
// code into the 2 that wakes the session: a usage error of an older amq
// also exits 2, and as a ring it would start a turn at every turn end.
func coopHookCommand(bin, store, verb string) string {
	bound := func(env string) string { return `[ -e ` + shellQuote(store+"/") + `"${` + env + `-}".json ]` }
	gate := coopHookMarker + `[ -n "${AM_ME-}" ] || ` + bound(envClaudeSession) + ` || ` + bound(envClaudeHostSession) + ` || exit 0; `
	amq := "--no-update-check coop hook " + verb
	switch verb {
	case "stop", "prompt", "pre-compact":
		return gate + hookfile.GuardAbsentBinary(bin, "", amq) + " || true"
	case "wait":
		return gate + hookfile.GuardAbsentBinary(bin, "", amq) + "; [ $? -ne " + strconv.Itoa(harness.ClaudeRewakeRingExit) + " ] || exit 2"
	}
	return gate + hookfile.GuardAbsentBinary(bin, "exec ", amq)
}

// ownsCoopHook returns the test for the co-op commands an entry replaces:
// the waiter's entries (wait) or the other co-op entries. An event chain
// holds one of each.
func ownsCoopHook(wait bool) func(command string) bool {
	return func(command string) bool {
		return strings.HasPrefix(command, coopHookMarker) && strings.Contains(command, " --no-update-check coop hook wait;") == wait
	}
}

// coopWaitTimeout is the waiter's hook timeout in seconds. Claude Code
// ends the hook at its timeout, and the session then has no doorbell until
// its next turn end or start, so it is long: 7 days.
const coopWaitTimeout = 7 * 24 * 60 * 60

func coopHooks(bin, store string) []hookfile.CommandHook {
	return []hookfile.CommandHook{
		{
			Event:   "PreCompact",
			Marker:  coopHookMarker,
			Command: coopHookCommand(bin, store, "pre-compact"),
			Timeout: 2,
			Owns:    ownsCoopHook(false),
		},
		{
			Event:   "SessionStart",
			Matcher: coopSessionStartSources,
			Marker:  coopHookMarker,
			Command: coopHookCommand(bin, store, "session-start"),
			Timeout: 2,
			Owns:    ownsCoopHook(false),
		},
		{
			Event:   "Stop",
			Marker:  coopHookMarker,
			Command: coopHookCommand(bin, store, "stop"),
			Timeout: 2,
			Owns:    ownsCoopHook(false),
		},
		{
			Event:   "UserPromptSubmit",
			Marker:  coopHookMarker,
			Command: coopHookCommand(bin, store, "prompt"),
			Timeout: 2,
			Owns:    ownsCoopHook(false),
		},
		coopWaitHook(bin, store, "SessionStart", coopSessionStartSources),
		coopWaitHook(bin, store, "Stop", ""),
	}
}

// coopWaitHook is the waiter's entry in one event chain. A session start
// arms it for a session that waits for its first turn; every turn end arms
// it again.
func coopWaitHook(bin, store, event, matcher string) hookfile.CommandHook {
	return hookfile.CommandHook{
		Event:       event,
		Matcher:     matcher,
		Marker:      coopHookMarker,
		Command:     coopHookCommand(bin, store, "wait"),
		Timeout:     coopWaitTimeout,
		AsyncRewake: true,
		Owns:        ownsCoopHook(true),
	}
}

// codexCoopWaitCommand is the command of the Codex wait hook. The gate
// starts no amq unless the shell has AM_ME or a Codex thread was ever bound
// (amq coop join or coop exec wrote the store's threads directory). The
// receiver is a verb of its own, so an older amq at this path refuses it on
// stderr alone and prints nothing on stdout, which Codex reads. The shell
// stays as the parent and ends in || true: exit 2 means something to Codex
// on Stop, and an older amq exits 2 on the unknown verb.
// The stop entry has a marker of its own: the editor owns one entry per
// marker and event chain, and the async wait hook already owns the first.
const codexStopHookMarker = seatstatus.CodexCoopStopHookMarker

const (
	codexCoopHookLabel     = "AMQ mail notice"
	codexCoopStopHookLabel = "AMQ mail check at stop"
)

func codexCoopWaitCommand(bin, threads string) string {
	return codexCoopCommand(bin, threads, coopHookMarker, "codex-wait")
}

// codexCoopPromptCommand is the command of the Codex prompt hook, with the
// gate and the ending of the wait command: Codex reads stdout and gives
// exit 2 a meaning on UserPromptSubmit too.
func codexCoopPromptCommand(bin, threads string) string {
	return codexCoopCommand(bin, threads, coopHookMarker, "codex-prompt")
}

// codexCoopStopCommand is the synchronous notice of an attended turn end.
func codexCoopStopCommand(bin, threads string) string {
	return codexCoopCommand(bin, threads, codexStopHookMarker, "codex-stop")
}

func codexCoopCommand(bin, threads, marker, verb string) string {
	return marker + `[ -n "${AM_ME-}" ] || [ -d ` + shellQuote(threads) + ` ] || exit 0; ` +
		hookfile.GuardAbsentBinary(bin, "", "--no-update-check coop hook "+verb) + " || true"
}

// codexCoopHooks are the Codex co-op entries. The wait hook: a session
// start arms it for a chat that waits for its first turn, and every turn
// end arms it again; Codex runs an async hook in the background for the
// thread. The prompt hook runs in the person's submit, so it is short.
func codexCoopHooks(bin, threads string) []hookfile.CommandHook {
	hooks := make([]hookfile.CommandHook, 0, len(codexCoopHookEvents))
	for _, event := range codexCoopWaitEvents {
		hooks = append(hooks, hookfile.CommandHook{
			Event:         event,
			Marker:        coopHookMarker,
			StatusMessage: codexCoopHookLabel,
			Command:       codexCoopWaitCommand(bin, threads),
			Timeout:       coopWaitTimeout,
			Async:         true,
		})
	}
	return append(hooks,
		hookfile.CommandHook{
			Event:         codexCoopPromptEvent,
			Marker:        coopHookMarker,
			StatusMessage: codexCoopHookLabel,
			Command:       codexCoopPromptCommand(bin, threads),
			Timeout:       2,
		},
		hookfile.CommandHook{
			Event:         "Stop",
			Marker:        codexStopHookMarker,
			StatusMessage: codexCoopStopHookLabel,
			Command:       codexCoopStopCommand(bin, threads),
			Timeout:       2,
		})
}

// codexCoopHooksPath is the user hooks file Codex reads:
// $CODEX_HOME/hooks.json.
func codexCoopHooksPath() (string, error) {
	codexHome, err := codexHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(absPath(filepath.Clean(codexHome)), "hooks.json"), nil
}

// codexCoopHookTrustNote is printed after a Codex install: Codex skips a
// new or changed hook until the person approves it, and a chat opened
// before that does not run it.
const codexCoopHookTrustNote = "Codex runs the new hooks only after you approve them: open Settings > Hooks in the\n" +
	"Codex app (/hooks in the CLI) and approve \"" + codexCoopHookLabel + "\" and \"" + codexCoopStopHookLabel + "\", then start a\n" +
	"new chat and run amq coop join in it.\n"

// coopHookHarness reads --harness of install-hooks and uninstall-hooks.
func coopHookHarness(name string) (codex bool, err error) {
	switch name {
	case "claude":
		return false, nil
	case "codex":
		return true, nil
	}
	return false, UsageError("--harness must be claude or codex")
}

func runCoopInstallHooks(args []string) error {
	fs := flag.NewFlagSet("coop install-hooks", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "Print the hooks without changing the settings file")
	harnessName := fs.String("harness", "claude", "claude, or codex for the hooks of a joined Codex chat")
	seatStatus := fs.Bool("seat-status", false, "Also report Claude seat status through AMQ presence")
	usage := usageWithFlags(fs, "amq coop install-hooks [--dry-run] [--harness claude|codex] [--seat-status]",
		"Install the co-op hooks in $CLAUDE_CONFIG_DIR/settings.json (default",
		"~/.claude/settings.json), or with --harness codex the wait, attended-stop",
		"notice and prompt hooks in $CODEX_HOME/hooks.json.",
		"",
		"SessionStart (startup, resume, clear, compact) gives the agent its co-op",
		"preamble: handle, session, peers, unread count, the command that lists",
		"requests still owed an answer, and what announces new mail.",
		"Stop blocks a stop once for unread mail that no wake doorbell will announce.",
		"PreCompact records when compaction starts; the wake bounds its grace so",
		"it does not type into the compacting editor. The existing SessionStart",
		"compact hook ends the bounded grace and resumes delivery.",
		"UserPromptSubmit adds context with the unread count to the person's prompt.",
		"A seat with an earlier hook installation adds this entry at the next install.",
		"The wait hook, on SessionStart and Stop, is the doorbell of a session that no",
		"wake rings, such as a session of the Claude Code desktop app: it runs in the",
		"background (asyncRewake) and wakes the session when mail arrives. It stops",
		"after 7 days without a turn; the next turn starts it again.",
		"",
		"The hooks run only in sessions that take part: sessions with AM_ME set, which",
		"amq coop exec and amq launch set, and sessions bound with amq coop join.",
		"Other Claude Code sessions start no amq.",
		"With --seat-status, separate Claude hooks record running and idle in presence",
		"hook_activity. A new prompt clears a manual finished status. Other events do",
		"not change the manual status, note or last_seen heartbeat. After an upgrade,",
		"rerun install-hooks to refresh host proof; doctor warns about old entries.",
		"Host proof supports macOS and Linux; other platforms write no activity.",
		"Notification and StopFailure need Claude 2.1.78 or later. If Claude is on",
		"PATH but its version cannot be read, installation fails before any write;",
		"run it again. If Claude is absent, existing optional entries are kept.",
		"A known version below 2.1.78 removes those unsupported entries.",
		"Without --seat-status the installed entries are unchanged.",
		"",
		"With --harness codex, the wait hook runs on SessionStart and Stop as an async",
		"Codex hook and is the doorbell of a chat bound with amq coop join: it queues",
		"the doorbell to the chat's thread when mail arrives. Codex runs it only after",
		"you approve it, in a chat opened after that. It stops after 7 days without",
		"a turn, or when Codex unloads the chat; the next turn starts it again.",
		"The prompt hook runs on UserPromptSubmit and adds context with the unread",
		"count to the person's prompt in a joined chat. A seat with an earlier hook",
		"installation adds this entry at the next install; approve it in Codex.",
		"The attended-stop hook runs synchronously at a turn end and shows unread",
		"mail as a warning, without a block or continuation; reinstall and approve",
		"it to add this entry to an earlier hook installation.",
		"With AMQ_SEAT_STATUS=1, these plain co-op hooks also record Codex running",
		"and idle in presence hook_activity.",
		"",
		"Running again keeps the same entries and replaces entries of another amq",
		"binary. Other settings and hooks are not changed. It also lists old project",
		"hook entries that run the co-op scripts; remove them, or both run.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	codex, err := coopHookHarness(*harnessName)
	if err != nil {
		return err
	}
	if *seatStatus && codex {
		return UsageError("--seat-status is supported only with --harness claude")
	}
	// Installation writes the selected command. Launch reports PATH durability
	// through its per-seat warning contract.
	bin, _, err := launch.HookAMQExecutable("", "")
	if err != nil {
		return fmt.Errorf("resolve the amq binary for the co-op hooks: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home for the co-op hooks: %w", err)
	}
	if codex {
		return installCodexCoopHooks(codexCoopHooks(bin, harnessidentity.CodexThreadsDir(home)), *dryRun)
	}
	hooks := coopHooks(bin, harnessidentity.ClaudeSessionsDir(home))
	seatStatusInstalled, err := seatStatusHooksInstalled(home)
	if err != nil {
		return err
	}
	var statusHooks []hookfile.CommandHook
	versionKnown := false
	if *seatStatus || seatStatusInstalled {
		version, known, probeErr := dialogguard.ProbeClaudeVersion()
		if probeErr != nil && !errors.Is(probeErr, exec.ErrNotFound) && !errors.Is(probeErr, errors.ErrUnsupported) {
			return fmt.Errorf("cannot verify Claude version for seat-status hooks: %w; run the command again", probeErr)
		}
		versionKnown = known
		statusHooks = coopSeatStatusHooks(bin, version, known)
		hooks = append(hooks, statusHooks...)
		if !known {
			if err := writeStdout("Claude version is unknown: %v; keeping existing optional seat-status hooks and adding only the three base events\n", probeErr); err != nil {
				return err
			}
		} else if len(statusHooks) < len(coopSeatStatusHookEvents) {
			if err := writeStdout("Claude %d.%d.%d does not support the Notification and StopFailure hooks; they are not installed\n", version[0], version[1], version[2]); err != nil {
				return err
			}
		}
	}
	if *dryRun {
		for _, hook := range hooks {
			matcher := hook.Matcher
			if matcher == "" {
				matcher = "(all)"
			}
			if err := writeStdout("%s\t%s\t%s\n", hook.Event, matcher, hook.Command); err != nil {
				return err
			}
		}
		return writeLegacyCoopHookEntries()
	}
	if (*seatStatus || seatStatusInstalled) && versionKnown && len(statusHooks) < len(coopSeatStatusHookEvents) {
		if err := removeUnsupportedSeatStatusHooks(home, statusHooks); err != nil {
			return err
		}
	}
	if err := claude.InstallCommandHooks(home, hooks); err != nil {
		return err
	}
	if err := writeStdout("co-op hooks installed in %s\n", claude.SettingsPath(home)); err != nil {
		return err
	}
	return writeLegacyCoopHookEntries()
}

// seatStatusHooksInstalled reports whether an earlier opt-in left status
// entries whose binary a plain reinstall must refresh.
func seatStatusHooksInstalled(home string) (bool, error) {
	for _, event := range coopSeatStatusHookEvents {
		commands, err := claude.MarkedHookCommands(home, event, coopSeatStatusHookMarker)
		if err != nil {
			return false, err
		}
		if len(commands) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func removeUnsupportedSeatStatusHooks(home string, hooks []hookfile.CommandHook) error {
	enabled := map[string]bool{}
	for _, hook := range hooks {
		enabled[hook.Event] = true
	}
	for _, event := range []string{"Notification", "StopFailure"} {
		if !enabled[event] {
			if err := claude.UninstallCommandHooks(home, coopSeatStatusHookMarker, []string{event}); err != nil {
				return err
			}
		}
	}
	return nil
}

// installCodexCoopHooks writes the Codex co-op entries after the
// person's own, so the trust keys of their hooks do not move.
func installCodexCoopHooks(hooks []hookfile.CommandHook, dryRun bool) error {
	if dryRun {
		for _, hook := range hooks {
			mode := ""
			if hook.Async {
				mode = " async"
			}
			if err := writeStdout("%s\t(all)\ttimeout=%ds%s\t%s\n", hook.Event, hook.Timeout, mode, hook.Command); err != nil {
				return err
			}
		}
		return nil
	}
	path, err := codexCoopHooksPath()
	if err != nil {
		return err
	}
	if _, err := hookfile.InstallCommandHooksAt(path, hooks); err != nil {
		return err
	}
	return writeStdout("co-op hooks installed in %s\n%s", path, codexCoopHookTrustNote)
}

func runCoopUninstallHooks(args []string) error {
	fs := flag.NewFlagSet("coop uninstall-hooks", flag.ContinueOnError)
	harnessName := fs.String("harness", "claude", "claude, or codex")
	seatStatus := fs.Bool("seat-status", false, "Remove only Claude seat-status hooks")
	usage := usageWithFlags(fs, "amq coop uninstall-hooks [--harness claude|codex] [--seat-status]",
		"Remove the co-op hooks (AMQ_COOP_HOOK, AMQ_COOP_STOP_HOOK and AMQ_SEAT_STATUS_HOOK entries) from",
		"$CLAUDE_CONFIG_DIR/settings.json (default ~/.claude/settings.json), or with",
		"--harness codex from $CODEX_HOME/hooks.json.",
		"Other settings and hooks are not changed. With --seat-status only the activity chain",
		"is removed. Existing hook chains and empty arrays are preserved.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	codex, err := coopHookHarness(*harnessName)
	if err != nil {
		return err
	}
	if *seatStatus && codex {
		return UsageError("--seat-status is supported only with --harness claude")
	}
	if codex {
		path, err := codexCoopHooksPath()
		if err != nil {
			return err
		}
		if err := hookfile.UninstallCommandHooksAt(path, coopHookMarker, codexCoopHookEvents); err != nil {
			return err
		}
		if err := hookfile.UninstallCommandHooksAt(path, codexStopHookMarker, []string{"Stop"}); err != nil {
			return err
		}
		return writeStdout("co-op hooks removed from %s\n", path)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home for the co-op hooks: %w", err)
	}
	if *seatStatus {
		if err := claude.UninstallCommandHooks(home, coopSeatStatusHookMarker, coopSeatStatusHookEvents); err != nil {
			return err
		}
		return writeStdout("co-op seat-status hooks removed from %s\n", claude.SettingsPath(home))
	}
	if err := claude.UninstallCommandHooks(home, coopHookMarker, coopHookEvents); err != nil {
		return err
	}
	if err := claude.UninstallCommandHooks(home, coopSeatStatusHookMarker, coopSeatStatusHookEvents); err != nil {
		return err
	}
	return writeStdout("co-op hooks removed from %s\n", claude.SettingsPath(home))
}

// writeLegacyCoopHookEntries lists the project hook entries under the
// current directory that still run the old co-op scripts.
func writeLegacyCoopHookEntries() error {
	entries, err := legacyCoopHookEntries(".")
	if err != nil {
		return writeStderr("warning: %v\n", err)
	}
	if len(entries) == 0 {
		return nil
	}
	if err := writeStdout("Remove these project hook entries; they run co-op scripts AMQ no longer ships:\n"); err != nil {
		return err
	}
	for _, entry := range entries {
		if err := writeStdout("  %s\n", entry); err != nil {
			return err
		}
	}
	return nil
}
