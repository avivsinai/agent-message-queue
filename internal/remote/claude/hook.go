package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// Stop-hook bridge: the hook is how the adapter learns a submitted turn ENDED
// — the transcript user line proves the payload was
// accepted and the assistant line proves the turn started, but only the
// Stop event carries the completion signal. The installer writes the hook
// into the TARGET's ~/.claude/settings.json; the receiver subcommand is
// fail-open by contract (exit 0 on ANY error) so a broken bridge can never
// block Claude Code — Claude Code's blocking-error code is exit 2.

// stopHookMarker is the settings.json ownership signal: every hook command
// the installer writes STARTS with this env assignment, and uninstall
// removes exactly the entries whose nested commands all carry it. It is an
// assignment, not the command word: the shell runs the quoted binary that
// follows it (an `AMQ_STOP_HOOK_BIN=<bin> claude stop-hook` form would
// execute the program `claude`).
const stopHookMarker = "AMQ_STOP_HOOK=1 "

// stopHookType is the hook event name in settings.json.
const stopHookType = "Stop"

// promptHookMarker owns the prompt hook's entry as stopHookMarker owns the
// Stop hook's; promptHookType is its event.
const (
	promptHookMarker = "AMQ_PROMPT_HOOK=1 "
	promptHookType   = "UserPromptSubmit"
)

var (
	stopHook        = hookfile.Spec{Event: stopHookType, Marker: stopHookMarker}
	permissionSpec  = hookfile.Spec{Event: permissionHookType, Marker: permissionHookMarker}
	promptHook      = hookfile.Spec{Event: promptHookType, Marker: promptHookMarker}
	gateHook        = hookfile.Spec{Event: gateHookType, Marker: gateHookMarker}
	gatePostHook    = hookfile.Spec{Event: gatePostHookType, Marker: gateHookMarker}
	gateFailureHook = hookfile.Spec{Event: gateFailureHookType, Marker: gateHookMarker}
	gateDeniedHook  = hookfile.Spec{Event: gateDeniedHookType, Marker: gateHookMarker}
)

func gateSpecs() []hookfile.Spec {
	return []hookfile.Spec{gateHook, gatePostHook, gateFailureHook, gateDeniedHook}
}

// InstallPermissionHookAt adds the PermissionRequest hook to the settings
// file settings with no opt-in record, as a binary before the opt-in did,
// and reports whether it changed the file. bin must be absolute.
func InstallPermissionHookAt(home, settings, bin string) (bool, error) {
	if !filepath.IsAbs(bin) {
		return false, fmt.Errorf("the hook binary %q must be an absolute path", bin)
	}
	return hookfile.Replace(settings, permissionSpec, permissionHookEntry(home, bin, permissionHookType))
}

// InstallCommandHooks is hookfile.InstallCommandHooksAt for the user
// settings file.
func InstallCommandHooks(home string, hooks []hookfile.CommandHook) error {
	_, err := hookfile.InstallCommandHooksAt(SettingsPath(home), hooks)
	return err
}

// UninstallCommandHooks removes the entries marked with marker from each
// event chain of the user settings file.
func UninstallCommandHooks(home, marker string, events []string) error {
	return hookfile.UninstallCommandHooksAt(SettingsPath(home), marker, events)
}

// MarkedHookCommands lists the commands marked with marker in the event
// chain of the user settings file. A missing file lists none.
func MarkedHookCommands(home, event, marker string) ([]string, error) {
	return hookfile.MarkedHookCommandsAt(SettingsPath(home), event, marker)
}

// InstalledGateHookBinary returns the executable named by the one installed
// Claude PreToolUse gate command. A missing, duplicated, or unrecognized
// command is a doctor finding, never a reason to substitute another binary.
func InstalledGateHookBinary(home string) (string, error) {
	commands, err := MarkedHookCommands(home, gateHookType, gateHookMarker)
	if err != nil {
		return "", err
	}
	if len(commands) == 0 {
		return "", fmt.Errorf("claude PreToolUse gate hook is not installed")
	}
	if len(commands) != 1 {
		return "", fmt.Errorf("claude PreToolUse gate hook is installed %d times", len(commands))
	}
	match := gateHookBinRe.FindStringSubmatch(commands[0])
	if match == nil {
		return "", fmt.Errorf("claude PreToolUse gate hook has an unrecognized command")
	}
	return shellUnquote(match[1]), nil
}

// InstalledGateLearningHook reports whether the complete current gate group,
// including PermissionDenied, is installed with one recognized executable.
func InstalledGateLearningHook(home string) bool {
	binary, err := InstalledGateHookBinary(home)
	if err != nil {
		return false
	}
	disabled, err := HooksDisabledAt(SettingsPath(home))
	if err != nil || disabled {
		return false
	}
	resolved, err := exec.LookPath(binary)
	if err != nil {
		return false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	for _, spec := range gateSpecs() {
		commands, err := MarkedHookCommands(home, spec.Event, spec.Marker)
		if err != nil || len(commands) != 1 {
			return false
		}
		match := gateHookBinRe.FindStringSubmatch(commands[0])
		if match == nil || shellUnquote(match[1]) != binary {
			return false
		}
	}
	form, err := kindForm(home, SettingsPath(home), HookGate)
	return err == nil && form == HookFormCurrent
}

// PermissionHookState is StopHookState for the PermissionRequest entry in
// the settings file settings.
func PermissionHookState(settings string) (string, error) {
	return hookState(settings, permissionSpec)
}

// PermissionHookCommand is the command of the one marked PermissionRequest
// hook in the settings file settings, "" when it does not hold exactly one.
func PermissionHookCommand(settings string) (string, error) {
	cmds, err := hookfile.InstalledCommands(settings, permissionSpec)
	if err != nil || len(cmds) != 1 {
		return "", err
	}
	return cmds[0], nil
}

// OtherPermissionHookNote is what doctor and the installer say when a
// settings file holds a PermissionRequest hook that is not AMQ's.
const OtherPermissionHookNote = "another PermissionRequest hook is installed; Claude Code applies its decision only after AMQ's approval hook ends, so it has no effect while a dialog waits for Buzz"

// OtherPermissionHooks returns the commands of the PermissionRequest
// command hooks in the settings file settings that are not AMQ's. Every
// hook command AMQ installs starts with an AMQ_ marker.
func OtherPermissionHooks(settings string) ([]string, error) {
	cmds, err := hookfile.InstalledCommands(settings, hookfile.Spec{Event: permissionHookType, Match: func(string) bool { return true }})
	if err != nil {
		return nil, err
	}
	var others []string
	for _, cmd := range cmds {
		if cmd != "" && !strings.HasPrefix(cmd, "AMQ_") {
			others = append(others, cmd)
		}
	}
	return others, nil
}

// Forms of an installed hook command (StopHookForm, PermissionHookForm).
const (
	// HookFormCurrent is what the installer writes now for that binary.
	HookFormCurrent = "current"
	// HookFormUngated starts amq-remote on every event in every session.
	HookFormUngated = "ungated"
	// HookFormStale is gated but differs from what the installer writes
	// now: its gate names paths this home no longer resolves, or its
	// timeout or form is older. The gate may skip a state the receiver
	// reads.
	HookFormStale = "stale"
)

var (
	stopHookBinRe       = regexp.MustCompile(`'((?:[^']|'\\'')*)' claude stop-hook$`)
	permissionHookBinRe = regexp.MustCompile(`'((?:[^']|'\\'')*)' claude permission-hook(?: --wait [0-9]+)?$`)
	promptHookBinRe     = regexp.MustCompile(`'((?:[^']|'\\'')*)' claude prompt-hook$`)
	gateHookBinRe       = regexp.MustCompile(`'((?:[^']|'\\'')*)' claude gate-hook(?:; fi| \|\| :; fi)$`)
)

// StopHookForm reports the form of the one installed Stop hook in the
// settings file settings, "" when it does not hold exactly one. home roots
// the markers the current form's gate names.
func StopHookForm(home, settings string) (string, error) {
	return kindForm(home, settings, HookStop)
}

// PermissionHookForm is StopHookForm for the PermissionRequest hook.
func PermissionHookForm(home, settings string) (string, error) {
	return kindForm(home, settings, HookApproval)
}

// PromptHookForm is StopHookForm for the UserPromptSubmit hook.
func PromptHookForm(home, settings string) (string, error) {
	return kindForm(home, settings, HookPrompt)
}

// kindForm is the form of the one installed hook of kind, compared with the
// entry its row renders for the binary the command names.
func kindForm(home, settings, kind string) (string, error) {
	row := hookKinds[kind]
	primary := ""
	for i, spec := range row.specs {
		form, err := hookForm(settings, spec, row.conditional, func(cmd string) []byte {
			m := row.binRe.FindStringSubmatch(cmd)
			if m == nil {
				return nil
			}
			return row.entry(home, shellUnquote(m[1]), spec.Event)
		})
		if err != nil {
			return "", err
		}
		if i == 0 {
			primary = form
			// Preserve recognition of legacy primary hooks. A current
			// primary additionally requires all of its event groups.
			if primary != HookFormCurrent {
				return primary, nil
			}
			continue
		}
		if form != HookFormCurrent {
			return HookFormStale, nil
		}
	}
	return primary, nil
}

// FormFlagged reports whether doctor flags an installed hook's form, so
// doctor --fix and the machine agent upgrade it.
func FormFlagged(form string) bool {
	return form == HookFormStale || form == HookFormUngated
}

// hookForm compares the one marked group of spec's chain with the group
// render builds from its command, nil when the command does not parse.
func hookForm(path string, spec hookfile.Spec, conditional func(string) bool, render func(cmd string) []byte) (string, error) {
	groups, err := hookfile.MarkedGroups(path, spec)
	if err != nil || len(groups) != 1 {
		return "", err
	}
	cmds, err := hookfile.InstalledCommands(path, spec)
	if err != nil || len(cmds) != 1 {
		return "", err
	}
	switch {
	case render(cmds[0]) == nil:
		return HookFormStale, nil
	case !conditional(cmds[0]):
		return HookFormUngated, nil
	case hookfile.SameJSON(groups[0], render(cmds[0])):
		return HookFormCurrent, nil
	}
	return HookFormStale, nil
}

func shellUnquote(s string) string { return strings.ReplaceAll(s, `'\''`, `'`) }

// Hook states in a settings file (StopHookState, PermissionHookState).
const (
	HookPresent  = "installed"
	HookMissing  = "missing"
	HookDisabled = "disabled" // present, but disableAllHooks is true
)

// StopHookState reports whether the user settings file under home holds the
// AMQ Stop hook, and whether that file disables all hooks. Without an
// effective hook a Claude request is admitted but never completes. It reads
// only ~/.claude/settings.json, through the installer's bounded reader;
// project or managed settings can still change the effective result.
func StopHookState(home string) (string, error) {
	return StopHookStateAt(SettingsPath(home))
}

// StopHookStateAt is StopHookState for the settings file at path.
func StopHookStateAt(path string) (string, error) {
	return hookState(path, stopHook)
}

// PromptHookStateAt is StopHookStateAt for the UserPromptSubmit hook.
func PromptHookStateAt(path string) (string, error) {
	return hookState(path, promptHook)
}

func hookState(path string, spec hookfile.Spec) (string, error) {
	raw, err := hookfile.ReadBounded(path)
	if errors.Is(err, os.ErrNotExist) {
		return HookMissing, nil
	}
	if err != nil {
		return "", err
	}
	found, err := spec.Installed(raw)
	if err != nil {
		return "", err
	}
	switch {
	case !found:
		return HookMissing, nil
	case disablesAllHooks(raw):
		return HookDisabled, nil
	}
	return HookPresent, nil
}

// HooksDisabledAt reports whether the settings file at path sets
// disableAllHooks, so Claude Code runs none of its hooks unless a project
// or managed setting turns them on again.
func HooksDisabledAt(path string) (bool, error) {
	raw, err := hookfile.ReadBounded(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return disablesAllHooks(raw), nil
}

func disablesAllHooks(raw []byte) bool {
	var root struct {
		DisableAllHooks bool `json:"disableAllHooks"`
	}
	_ = json.Unmarshal(raw, &root)
	return root.DisableAllHooks
}

// SettingsPath is the user settings.json Claude Code reads for the user
// whose home is home, and the file every AMQ Claude hook installer writes.
func SettingsPath(home string) string {
	return filepath.Join(harness.ClaudeConfigDir(home), "settings.json")
}

// stopHookCommand is the shell command the hook runs: the ownership marker
// assignment, then the bound-session gate, then the single-quoted binary,
// exec'd so Claude's signals reach it.
func stopHookCommand(home, bin string) string {
	return gatedCommand(stopHookMarker, home, bin, "stop-hook")
}

// promptHookCommand is stopHookCommand for the prompt hook: the same gate,
// so a session that no attachment serves starts nothing at a prompt. The
// receiver finds its endpoints through the attachment sentinels, which the
// gate tests.
func promptHookCommand(home, bin string) string {
	return gatedCommand(promptHookMarker, home, bin, "prompt-hook")
}

// gatedCommand is marker, a gate of shell tests, then `[ ! -e '<bin>' ] ||
// exec '<bin>' claude <sub>`. The gate repeats what the Stop receiver reads
// before it writes
// (stopSessionAllowed): the binding env path, the binding file and every
// binding in the bindings directory under the AMQ home that home resolves
// now, and the attachment sentinels under $HOME, the home the receiver
// resolves. With none of them present the receiver acts on nothing, so the
// hook starts nothing.
func gatedCommand(marker, home, bin, sub string) string {
	remote := filepath.Join(amqhome.Under(home), "remote")
	return marker + `[ -z "${` + binding.EnvPath + `-}" ] && [ ! -e ` + shellQuote(filepath.Join(remote, "binding.json")) +
		` ] && [ ! -e "$HOME/.claude/sessions/amq-bound" ] && ` + noLiveBindingTest(filepath.Join(remote, "bindings")) +
		` || ` + hookfile.GuardAbsentBinary(bin, "exec ", "claude "+sub)
}

// noLiveBindingTest is a shell test that succeeds when the bindings
// directory dir holds no binding. A tombstone is no binding, so a directory
// of tombstones alone passes. A path the shell cannot list as a plain
// directory, or an entry it cannot classify, fails the test, so the
// receiver decides. Under zsh an unmatched glob is an error, so the test
// turns on nullglob there; sh and bash keep the pattern itself, which
// names no file.
func noLiveBindingTest(dir string) string {
	d := shellQuote(dir)
	return `{ [ -z "${ZSH_VERSION-}" ] || setopt nullglob; } && [ ! -L ` + d + ` ] && { [ ! -e ` + d +
		` ] || { [ -d ` + d + ` ] && [ -r ` + d + ` ] && [ -x ` + d + ` ] && f= && for f in ` + d +
		`/*.json; do case $f in *` + binding.TombstoneSuffix + `) f= ;; esac; { [ -z "$f" ] || [ ! -e "$f" ]; } && [ ! -L "$f" ] || break; f=; done && [ -z "$f" ]; }; }`
}

// shellQuote single-quotes s for POSIX sh (Claude Code runs hook commands
// through the shell).
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// permissionHookCommand runs the PermissionRequest receiver by its
// absolute path, exec'd so Claude's TERM reaches it, and only
// when something can post a dialog: a machine agent's marker, or a binding
// (the binding env path, the binding file, a named binding that is not a
// tombstone) under the AMQ home that home resolves now. With none, no
// dialog can reach Buzz, so the hook starts nothing and the terminal dialog
// decides.
func permissionHookCommand(home, bin string) string {
	remote := filepath.Join(amqhome.Under(home), "remote")
	return permissionHookMarker + `[ ! -e "${` + binding.EnvPath + `-}" ] && [ ! -e ` + shellQuote(filepath.Join(remote, "binding.json")) +
		` ] && ` + noLiveBindingTest(filepath.Join(remote, "bindings")) + ` && f= && for f in ` +
		shellQuote(filepath.Join(remote, "acp", "agents", "_machine")) + `/*.json; do [ -e "$f" ] && break; f=; done && [ -z "$f" ] || ` +
		hookfile.GuardAbsentBinary(bin, "exec ", "claude permission-hook")
}

// permissionHookTimeout is the installed timeout of the PermissionRequest
// hook, in seconds, and the hook's own deadline but for a background
// subagent's dialog (backgroundAgentTimeout). The hook waits until Buzz or
// the terminal answers, so the timeout only bounds a dialog nobody answers
// for a day. Claude Code documents no maximum.
const permissionHookTimeout = 86400

// permissionHookEntry is the PermissionRequest group: no matcher, and the
// timeout permissionHookTimeout.
func permissionHookEntry(home, bin, _ string) []byte {
	return hookfile.CommandEntry(hookfile.CommandHook{Command: permissionHookCommand(home, bin), Timeout: permissionHookTimeout})
}

// gateHookEntry forces no transport: Claude owns the prompt after an ask.
// The receiver allows three seconds for policy and local Git discovery; the
// configured ten-second timeout leaves room for that receiver to answer.
func gateHookEntry(home, bin, event string) []byte {
	if event == gateDeniedHookType {
		command := gateHookMarker + `:; if [ -e ` + shellQuote(bin) + ` ]; then ` + gateHookMarker + shellQuote(bin) + ` claude gate-hook || :; fi`
		return hookfile.CommandEntry(hookfile.CommandHook{Command: command, Timeout: 5})
	}
	policy := shellQuote(filepath.Join(amqhome.Under(home), "one-way-actions.json"))
	missing := `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask","permissionDecisionReason":"AMQ gate executable is unavailable; owner approval is required for this call."}}`
	failure := `printf '%s\n' ` + shellQuote(missing) + ` || exit 2;`
	if event != gateHookType {
		failure = `printf '%s\n' ` + shellQuote("AMQ gate executable is unavailable; tool completion evidence was not recorded.") + ` >&2; exit 2;`
	}
	// A selected queue root holds the policy in its configuration. Without
	// the executable it is not safe to infer that policy is absent.
	policyTest := `[ -n "${AM_ROOT:-}" ] || [ -e ` + policy + ` ] || [ -L ` + policy + ` ]`
	command := gateHookMarker + `:; if [ ! -e ` + shellQuote(bin) + ` ]; then if ` + policyTest + `; then ` + failure + ` fi; else ` + gateHookMarker + `exec ` + shellQuote(bin) + ` claude gate-hook; fi`
	return hookfile.CommandEntry(hookfile.CommandHook{Command: command, Timeout: 10, OnFailure: "block"})
}

// stopHookEntry renders one Stop matcher group in Claude Code's settings
// schema: an OUTER object whose "hooks" array holds the command hook
// (https://code.claude.com/docs/en/hooks#configuration and
// internal/keepalive/hookinstall's SessionStart entry use the same shape).
// Stop takes no matcher. The receiver appends one line, so 5 seconds bounds
// a stuck file system without holding a stop longer.
func stopHookEntry(home, bin, _ string) []byte {
	return hookfile.CommandEntry(hookfile.CommandHook{Command: stopHookCommand(home, bin), Timeout: 5})
}

// promptHookTimeout is the installed timeout of the prompt hook, in
// seconds. The receiver ends its own run within a shorter budget; the
// timeout bounds a stuck start of the process.
const promptHookTimeout = 10

// promptHookEntry is the UserPromptSubmit group: no matcher, and the
// timeout promptHookTimeout.
func promptHookEntry(home, bin, _ string) []byte {
	return hookfile.CommandEntry(hookfile.CommandHook{Command: promptHookCommand(home, bin), Timeout: promptHookTimeout})
}

// PromptHookGroup renders the exact UserPromptSubmit group for owner display.
// It never writes settings or an opt-in record.
func PromptHookGroup(home, bin string) json.RawMessage {
	return json.RawMessage(promptHookEntry(home, bin, ""))
}

// StopHookPayload is the subset of Claude Code's Stop-hook stdin payload
// the receiver consumes (session identity + completion). Claude Code writes
// the transcript asynchronously, so the turn's final text may reach the
// transcript only after the hook runs; LastAssistantMessage carries it.
type StopHookPayload struct {
	SessionID            string `json:"session_id"`
	TranscriptPath       string `json:"transcript_path"`
	Cwd                  string `json:"cwd"`
	HookEventName        string `json:"hook_event_name"`
	LastAssistantMessage string `json:"last_assistant_message"`
}

// maxStopTextBytes bounds the final text one marker line carries. Escaped
// as JSON it stays within maxStopMarkerBytes, so a line is always read
// whole.
const maxStopTextBytes = 128 * 1024

// maxStopPayloadBytes bounds the hook's stdin. The payload carries the
// turn's whole final text, JSON-escaped; a cut payload does not decode and
// would leave the turn without its marker.
const maxStopPayloadBytes = 64 << 20

// sessionIDRe bounds the session id the receiver will turn into a file
// name: no separators, no dot segments.
var sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// RunStopHookReceiver is the fail-open receiver body: it appends one
// turn-completion marker line {"ts":<unix ms>,"session_id":"<sid>"}, with
// the turn's final text as "text" (and "truncated" when it was cut), to
// ~/.claude/sessions/amq-stop/<sid>.jsonl for the adapter's confirmation
// poller. EVERY error exits 0 — the hook must never block Claude Code
// (exit 2 is the harness's blocking code). It must also never HANG: the
// session id is validated before it becomes a path, and the marker is
// opened no-follow and non-blocking so a symlink or FIFO planted at the
// leaf is refused rather than followed or waited on. Scope limits who may
// append. It does not cap the file. With no binding
// file the receiver follows the attachment sentinel, so user off leaves
// writes in place while that attachment still owns the session.
func RunStopHookReceiver(home string, stdin io.Reader, stdout io.Writer) int {
	defer func() { _ = recover() }() // fail-open, unconditionally
	_ = stdout
	if !noFollowSupported {
		return 0 // no safe create on this platform
	}
	var payload StopHookPayload
	raw, err := io.ReadAll(io.LimitReader(stdin, maxStopPayloadBytes))
	if err != nil {
		return 0
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return 0
	}
	if !sessionIDRe.MatchString(payload.SessionID) {
		return 0
	}
	// An unbound session writes nothing. The check is before the marker
	// directory is created.
	if !stopSessionAllowed(home, payload.SessionID) {
		return 0
	}
	marker := stopMarkerPath(home, payload.SessionID)
	dir := filepath.Dir(marker)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return 0 // a symlinked marker directory is never written through
	}
	pre, preErr := os.Lstat(marker)
	if preErr == nil && !pre.Mode().IsRegular() {
		return 0
	}
	f, err := os.OpenFile(marker, os.O_APPEND|os.O_CREATE|os.O_WRONLY|openNoFollowFlag, 0o600)
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	// Same-file check before writing, behind the no-follow open: the description must
	// be the regular file the path names without following a link — the
	// one lstat saw, or, when the file was just created, the one a fresh
	// lstat sees now.
	post, err := f.Stat()
	if err != nil || !post.Mode().IsRegular() {
		return 0
	}
	if preErr != nil {
		if pre, err = os.Lstat(marker); err != nil || !pre.Mode().IsRegular() {
			return 0
		}
	}
	if !os.SameFile(pre, post) {
		return 0
	}
	m := map[string]any{"ts": time.Now().UnixMilli(), "session_id": payload.SessionID}
	if payload.LastAssistantMessage != "" {
		text, cut := protocol.TruncateText(payload.LastAssistantMessage, maxStopTextBytes)
		m["text"] = text
		if cut {
			m["truncated"] = true
		}
	}
	line, err := json.Marshal(m)
	if err != nil {
		return 0
	}
	_, _ = f.Write(append(line, '\n'))
	return 0
}

func stopMarkerPath(home, sessionID string) string {
	return filepath.Join(markerDir(home), "amq-stop", sessionID+".jsonl")
}

func stopBoundDir(home, sessionID string) string {
	return filepath.Join(markerDir(home), "amq-bound", sessionID)
}

// bindStopSession records one attachment's ownership of this session.
// Each attachment gets its own sentinel file, so one attachment's cleanup
// cannot drop a replacement that still owns the session. The file holds
// locator, the attachment's prompt locator, or nothing; its name is the
// returned token, which is the attachment's instance.
func bindStopSession(home, sessionID string, locator []byte) (string, error) {
	if !sessionIDRe.MatchString(sessionID) {
		return "", fmt.Errorf("stop session %q is not a file-safe id", sessionID)
	}
	if !noFollowSupported {
		return "", errUnsupportedPlatform
	}
	dir := stopBoundDir(home, sessionID)
	var f *os.File
	// Another attachment's unbind removes an empty directory, so a create
	// that loses that race makes the directory again, once.
	for attempt := 0; ; attempt++ {
		err := os.MkdirAll(dir, 0o700)
		if err == nil {
			var fi os.FileInfo
			if fi, err = os.Lstat(dir); err == nil && !fi.IsDir() {
				return "", fmt.Errorf("stop bound dir %s is not a plain directory", dir)
			}
		}
		if err == nil {
			f, err = os.CreateTemp(dir, "owner-")
		}
		if err == nil {
			break
		}
		if attempt > 0 || !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	token := filepath.Base(f.Name())
	_, werr := f.Write(locator)
	if err := errors.Join(werr, f.Close()); err != nil {
		removeRegular(f.Name())
		return "", err
	}
	return token, nil
}

// pruneStalePromptEndpoints removes the sentinels an earlier endpoint left
// for the same session, state directory, and target, except keep, the
// caller's own. Only a subscribed attachment calls it: core.Register runs
// after requests.Open takes the owner lock, while a serve that loses that
// lock builds its adapters but never subscribes them.
func pruneStalePromptEndpoints(home, sessionID, stateDir, target, keep string) {
	for _, endpoint := range PromptEndpoints(home, sessionID) {
		if endpoint.Instance != keep && endpoint.Target == target && filepath.Clean(endpoint.StateDir) == filepath.Clean(stateDir) {
			unbindStopSession(home, sessionID, endpoint.Instance)
		}
	}
}

// PromptEndpoint is one attachment that serves a session, as its sentinel
// file names it: the endpoint's state directory, the target, and the
// attachment instance (the sentinel's name).
type PromptEndpoint struct {
	StateDir, Target, Instance string
}

// promptLocator is the content of an attachment's sentinel file when the
// attachment can give a granted request's text at a prompt.
type promptLocator struct {
	StateDir string `json:"state_dir"`
	Target   string `json:"target"`
}

// The prompt hook's discovery of its endpoints is bounded, so the hook's one
// deadline covers it: it lists at most maxSentinelNames names of a session's
// sentinel directory, reads at most maxLocatorReads sentinels of them in name
// order (a read that fails or holds no locator counts), and at most
// maxLocatorBytes of each.
const (
	maxSentinelNames = 64
	maxLocatorReads  = 16
	maxLocatorBytes  = 4 << 10
)

// PromptEndpoints returns the attachments that serve session sessionID and
// give a granted request's text at a prompt: the regular sentinel files of
// the session, within the bounds above, read with no link followed, whose
// content is a locator with an absolute state directory and a target. An
// empty sentinel (an attachment built with no state directory) names none.
func PromptEndpoints(home, sessionID string) []PromptEndpoint {
	if !sessionIDRe.MatchString(sessionID) {
		return nil
	}
	dir := stopBoundDir(home, sessionID)
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return nil
	}
	entries, _ := d.ReadDir(maxSentinelNames)
	_ = d.Close()
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	var out []PromptEndpoint
	reads := 0
	for _, e := range entries {
		if reads == maxLocatorReads {
			break
		}
		if !e.Type().IsRegular() {
			continue
		}
		reads++
		raw, err := readRegularBounded(filepath.Join(dir, e.Name()), maxLocatorBytes)
		if err != nil {
			continue
		}
		var loc promptLocator
		if json.Unmarshal(raw, &loc) != nil || !filepath.IsAbs(loc.StateDir) || loc.Target == "" {
			continue
		}
		out = append(out, PromptEndpoint{StateDir: loc.StateDir, Target: loc.Target, Instance: e.Name()})
	}
	return out
}

// unbindStopSession drops one attachment's sentinel when that attachment
// unsubscribes. The marker stays while any other attachment still owns the
// session. This is not user off: off removes only the Buzz binding.
func unbindStopSession(home, sessionID, token string) {
	if !sessionIDRe.MatchString(sessionID) || !noFollowSupported || token == "" {
		return
	}
	removeRegular(filepath.Join(stopBoundDir(home, sessionID), token))
	if stopSentinelPresent(home, sessionID) {
		return
	}
	removeRegular(stopMarkerPath(home, sessionID))
	// The installed gate tests amq-bound itself, so the empty directories
	// go too: with nothing attached the Stop hook starts nothing.
	removeEmptyDir(stopBoundDir(home, sessionID))
	removeEmptyDir(filepath.Dir(stopBoundDir(home, sessionID)))
}

// removeEmptyDir removes path when it is a plain empty directory; a
// directory that holds anything stays.
func removeEmptyDir(path string) {
	if fi, err := os.Lstat(path); err == nil && fi.IsDir() {
		_ = os.Remove(path)
	}
}

func removeRegular(path string) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return
	}
	_ = os.Remove(path)
}

// stopSessionAllowed reports whether this Stop may write. A binding file
// decides on its own: write only when it names this session. Mailbox
// bindings have no native session, so a stale sentinel must not write.
// With no binding file, an attached sentinel is enough, including after
// user off while the endpoint attachment is still subscribed.
func stopSessionAllowed(home, sessionID string) bool {
	switch bindingDecision(home, sessionID) {
	case bindingAllow:
		return true
	case bindingDeny:
		return false
	default:
		return stopSentinelPresent(home, sessionID)
	}
}

func stopSentinelPresent(home, sessionID string) bool {
	entries, err := os.ReadDir(stopBoundDir(home, sessionID))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Type().IsRegular() {
			return true
		}
	}
	return false
}

const (
	bindingAbsent = iota
	bindingAllow
	bindingDeny
)

// bindingDecision reads every binding file: the legacy binding.json and each
// bindings/*.json beside it. Any readable file naming this session allows.
// Otherwise any binding file at all denies, readable or not. The hook
// process has only the Claude home, so an unset AMQ_REMOTE_BINDING resolves
// under that home.
func bindingDecision(home, sessionID string) int {
	path := filepath.Join(amqhome.Under(home), "remote", "binding.json")
	if p := strings.TrimSpace(os.Getenv(binding.EnvPath)); p != "" && filepath.IsAbs(p) {
		path = filepath.Clean(p)
	}
	exists := false
	if raw, err := readRegularBounded(path, bindingMaxBytes); !errors.Is(err, os.ErrNotExist) {
		exists = true
		if err == nil && nativeSessionIs(raw, sessionID) {
			return bindingAllow
		}
	}
	allow, present := bindingsDirState(filepath.Join(filepath.Dir(path), "bindings"), sessionID)
	if allow {
		return bindingAllow
	}
	if exists || present {
		return bindingDeny
	}
	return bindingAbsent
}

func nativeSessionIs(raw []byte, sessionID string) bool {
	var b struct {
		NativeSession string `json:"native_session"`
	}
	return json.Unmarshal(raw, &b) == nil && b.NativeSession == sessionID
}

// bindingMaxBytes matches the binding package's read bound.
const bindingMaxBytes = 64 << 10
