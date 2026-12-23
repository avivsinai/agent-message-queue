package hookinstall

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/keepalive/registry"
)

const (
	AgentBoth   = "both"
	AgentClaude = "claude"
	AgentCodex  = "codex"

	DefaultTimeout = 10 * time.Second

	// amqOwnedCommandPrefix marks every SessionStart hook command the AMQ
	// keepalive installer writes. buildHookCommand stamps each command with an
	// AMQ_KEEPALIVE_BIN= env assignment, so its presence is a reliable ownership
	// signal that does not require a separate marker file.
	amqOwnedCommandPrefix = "AMQ_KEEPALIVE_BIN="
)

const SessionStartScript = `#!/usr/bin/env bash
# SessionStart hook wrapper for amq-keepalive.
#
# This hook is intentionally non-blocking: it logs reattach failures and always
# returns an empty hook response so agent startup is not held hostage by AMQ.

set -u

BIN="${AMQ_KEEPALIVE_BIN:-amq-keepalive}"
ADAPTER="${AMQ_KEEPALIVE_ADAPTER:-}"
TARGET="${AMQ_KEEPALIVE_TARGET:-}"
REGISTRY="${AMQ_KEEPALIVE_REGISTRY:-}"
AMQ_BIN="${AMQ_KEEPALIVE_AMQ:-amq}"
SELF_BIN="${AMQ_KEEPALIVE_SELF:-$BIN}"
ROOT="${AMQ_KEEPALIVE_ROOT:-}"
BASE_ROOT="${AMQ_KEEPALIVE_BASE_ROOT:-}"
SESSION_NAME="${AMQ_KEEPALIVE_SESSION:-}"
ME="${AMQ_KEEPALIVE_ME:-}"
if [[ -n "${AMQ_KEEPALIVE_LOG:-}" ]]; then
    LOG_PATH="$AMQ_KEEPALIVE_LOG"
elif [[ -d "$HOME/.amq-keepalive" ]]; then
    LOG_PATH="$HOME/.amq-keepalive/session-start.log"
else
    LOG_PATH="$HOME/.amq/keepalive/session-start.log"
fi
DEFAULT_TIMEOUT_SECONDS=10
TIMEOUT_SECONDS="${AMQ_KEEPALIVE_TIMEOUT_SECONDS:-$DEFAULT_TIMEOUT_SECONDS}"
STDIN_TIMEOUT_SECONDS="${AMQ_KEEPALIVE_STDIN_TIMEOUT_SECONDS:-1}"
WAKE_TIMEOUT_MILLISECONDS="${AMQ_KEEPALIVE_WAKE_TIMEOUT_MILLISECONDS:-}"

if [[ -z "$ADAPTER" ]]; then
    if [[ -n "${CMUX_SURFACE_ID:-}" ]]; then
        ADAPTER="cmux"
    else
        ADAPTER="ghostty"
    fi
fi
if [[ "$ADAPTER" == "cmux" && -z "$TARGET" && -n "${CMUX_SURFACE_ID:-}" ]]; then
    TARGET="cmux:surface:${CMUX_SURFACE_ID}"
fi

if [[ "${AMQ_KEEPALIVE_DISABLED:-0}" == "1" ]]; then
    printf '{}\n'
    exit 0
fi

(umask 077 && mkdir -p "$(dirname "$LOG_PATH")") 2>/dev/null || true

# Every start appends to the log, so keep it bounded: past 1 MiB the current
# log becomes .1 (replacing the previous one) and a new log starts.
LOG_MAX_BYTES=1048576
if [[ -f "$LOG_PATH" ]]; then
    log_size="$(wc -c < "$LOG_PATH" 2>/dev/null)" || log_size=""
    log_size="${log_size//[[:space:]]/}"
    if [[ "$log_size" =~ ^[0-9]+$ && "$log_size" -ge "$LOG_MAX_BYTES" ]]; then
        mv -f "$LOG_PATH" "$LOG_PATH.1" 2>/dev/null || : > "$LOG_PATH" 2>/dev/null || true
    fi
fi

log() {
    printf '%s %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$*" >> "$LOG_PATH" 2>/dev/null || true
}

if ! [[ "$TIMEOUT_SECONDS" =~ ^[0-9]+$ && "$TIMEOUT_SECONDS" -gt 0 ]]; then
    log "invalid timeout ${TIMEOUT_SECONDS}; using ${DEFAULT_TIMEOUT_SECONDS}s"
    TIMEOUT_SECONDS="$DEFAULT_TIMEOUT_SECONDS"
fi
if ! [[ "$STDIN_TIMEOUT_SECONDS" =~ ^[0-9]+$ && "$STDIN_TIMEOUT_SECONDS" -gt 0 ]]; then
    STDIN_TIMEOUT_SECONDS=1
fi

outer_timeout_milliseconds=$((TIMEOUT_SECONDS * 1000))
default_wake_timeout_milliseconds=$((outer_timeout_milliseconds - 2000))
if [[ "$default_wake_timeout_milliseconds" -le 0 ]]; then
    default_wake_timeout_milliseconds=$((outer_timeout_milliseconds / 2))
fi
if [[ "$default_wake_timeout_milliseconds" -le 0 ]]; then
    default_wake_timeout_milliseconds=100
fi
if ! [[ "$WAKE_TIMEOUT_MILLISECONDS" =~ ^[0-9]+$ && "$WAKE_TIMEOUT_MILLISECONDS" -gt 0 ]]; then
    [[ -n "$WAKE_TIMEOUT_MILLISECONDS" ]] && log "invalid wake timeout ${WAKE_TIMEOUT_MILLISECONDS}ms; using ${default_wake_timeout_milliseconds}ms"
    WAKE_TIMEOUT_MILLISECONDS="$default_wake_timeout_milliseconds"
fi
if [[ "$WAKE_TIMEOUT_MILLISECONDS" -ge "$outer_timeout_milliseconds" ]]; then
    clamped_wake_timeout_milliseconds=$((outer_timeout_milliseconds - 500))
    if [[ "$clamped_wake_timeout_milliseconds" -le 0 ]]; then
        clamped_wake_timeout_milliseconds=100
    fi
    log "wake timeout ${WAKE_TIMEOUT_MILLISECONDS}ms must be shorter than outer ${outer_timeout_milliseconds}ms; using ${clamped_wake_timeout_milliseconds}ms"
    WAKE_TIMEOUT_MILLISECONDS="$clamped_wake_timeout_milliseconds"
fi

read_hook_input() {
    local line=""
    IFS= read -r -t "$STDIN_TIMEOUT_SECONDS" line || true
    printf '%s' "$line"
}

INPUT="$(read_hook_input 2>/dev/null || true)"

CWD=""
SOURCE=""
if command -v jq >/dev/null 2>&1 && [[ -n "$INPUT" ]]; then
    CWD="$(printf '%s' "$INPUT" | jq -r '.cwd // .workdir // .working_directory // empty' 2>/dev/null || true)"
    SOURCE="$(printf '%s' "$INPUT" | jq -r '.source // empty' 2>/dev/null || true)"
fi
if [[ -n "$CWD" && -d "$CWD" ]]; then
    cd "$CWD" 2>/dev/null || true
fi

SOURCE_LOWER="$(printf '%s' "$SOURCE" | tr '[:upper:]' '[:lower:]')"
case "$SOURCE_LOWER" in
    clear|compact)
        log "skip: SessionStart source=$SOURCE"
        printf '{}\n'
        exit 0
        ;;
esac

if [[ -z "$TARGET" ]]; then
    log "skip: no exact terminal target adapter=$ADAPTER"
    printf '{}\n'
    exit 0
fi

if ! command -v "$BIN" >/dev/null 2>&1; then
    log "skip: amq-keepalive binary not found: $BIN"
    printf '{}\n'
    exit 0
fi

args=(reattach --adapter "$ADAPTER" --amq "$AMQ_BIN" --wake-ready-timeout "${WAKE_TIMEOUT_MILLISECONDS}ms" --retire-detached)
[[ -n "${AMQ_KEEPALIVE_SELF:-}" ]] && args+=(--self "$SELF_BIN")
args+=(--target "$TARGET")
[[ -n "$REGISTRY" ]] && args+=(--registry "$REGISTRY")
[[ -n "$ROOT" ]] && args+=(--root "$ROOT")
[[ -n "$BASE_ROOT" ]] && args+=(--base-root "$BASE_ROOT")
[[ -n "$SESSION_NAME" ]] && args+=(--session "$SESSION_NAME")
[[ -n "$ME" ]] && args+=(--me "$ME")
[[ "${AMQ_KEEPALIVE_NO_START:-0}" == "1" ]] && args+=(--no-start)

# A lifecycle hook never spends its startup on a stale release-check cache.
export AMQ_NO_UPDATE_CHECK=1
run_reattach() {
    "$BIN" "${args[@]}" >> "$LOG_PATH" 2>&1
}

# GOLDEN-CHANGE: private exclusive timeout marker (mktemp 0700 dir) and process-group kill.
timeout_dir="$(mktemp -d "${TMPDIR:-/tmp}/amq-keepalive-timeout.XXXXXX" 2>/dev/null)" || {
    log "timeout marker: mktemp failed"
    printf '{}\n'
    exit 0
}
chmod 0700 "$timeout_dir" 2>/dev/null || true
timeout_marker="${timeout_dir}/flag"
trap 'rm -rf -- "$timeout_dir"' EXIT

set -m
(
    trap 'exit 143' TERM
    run_reattach
) 2>> "$LOG_PATH" &
reattach_pid=$!
set +m
(
    sleep "$TIMEOUT_SECONDS"
    if kill -0 "$reattach_pid" 2>/dev/null; then
        : > "$timeout_marker" 2>/dev/null || true
        kill -TERM -- -"$reattach_pid" 2>/dev/null || true
        sleep 1
        kill -KILL -- -"$reattach_pid" 2>/dev/null || true
    fi
) >/dev/null 2>&1 &
watchdog_pid=$!

wait "$reattach_pid" 2>/dev/null
status=$?
pkill -TERM -P "$watchdog_pid" 2>/dev/null || true
kill "$watchdog_pid" 2>/dev/null || true
wait "$watchdog_pid" 2>/dev/null || true

if [[ -f "$timeout_marker" ]]; then
    log "reattach timed out after ${TIMEOUT_SECONDS}s adapter=$ADAPTER target=${TARGET:-auto}"
    printf '{}\n'
    exit 0
fi

if [[ "$status" -eq 0 ]]; then
    log "reattach ok adapter=$ADAPTER target=${TARGET:-auto}"
else
    log "reattach failed status=$status adapter=$ADAPTER target=${TARGET:-auto}"
fi

printf '{}\n'
exit 0
`

type Options struct {
	Agent        string
	ScriptPath   string
	BinaryPath   string
	ClaudeConfig string
	CodexConfig  string
	Timeout      time.Duration
	DryRun       bool
}

type FileResult struct {
	Path    string `json:"path"`
	Changed bool   `json:"changed"`
}

type Result struct {
	Agent              string                 `json:"agent"`
	Script             FileResult             `json:"script"`
	Configs            map[string]FileResult  `json:"configs"`
	Commands           map[string]string      `json:"commands"`
	Snippets           map[string]interface{} `json:"snippets"`
	TimeoutSeconds     int                    `json:"timeout_seconds"`
	HookTimeoutSeconds int                    `json:"hook_timeout_seconds"`
	DryRun             bool                   `json:"dry_run"`
	Notes              []string               `json:"notes,omitempty"`
}

// UninstallOptions selects the configs an Uninstall edits. ScriptPath,
// BinaryPath and Timeout play no part: every AMQ-owned SessionStart entry
// goes, whichever binary, script or timeout it names.
type UninstallOptions struct {
	Agent        string
	ClaudeConfig string
	CodexConfig  string
	DryRun       bool
}

// UninstallResult reports each selected config and whether Uninstall
// changed it. The hook script under the keepalive home stays: another
// agent's or a custom config may still point to it.
type UninstallResult struct {
	Agent   string                `json:"agent"`
	Configs map[string]FileResult `json:"configs"`
	DryRun  bool                  `json:"dry_run"`
	Notes   []string              `json:"notes,omitempty"`
}

// ScriptKeptNote tells the person uninstall-hook leaves the hook script on
// disk for any config that still references it.
const ScriptKeptNote = "the hook script stays on disk; remove it only when no config references it"

// CodexRetrustNote tells the person that Codex skips a new or changed hook
// until it is trusted.
const CodexRetrustNote = "Codex runs a new or changed hook only after you trust it in /hooks"

func defaultScriptPath() (string, error) {
	home, err := registry.DefaultHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "hooks", "amq-keepalive-session-start.sh"), nil
}

func DefaultClaudeConfig() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(harness.ClaudeConfigDir(home), "settings.json"), nil
}

func DefaultCodexConfig() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(harness.CodexHome(home), "hooks.json"), nil
}

func Install(opts Options) (Result, error) {
	normalized, err := NormalizeOptions(opts)
	if err != nil {
		return Result{}, err
	}
	command := buildHookCommand(normalized.BinaryPath, normalized.ScriptPath, normalized.Timeout)
	hookTimeoutSeconds := hookTimeoutSecondsFor(normalized.Timeout)
	result := Result{
		Agent:              normalized.Agent,
		Configs:            map[string]FileResult{},
		Commands:           map[string]string{},
		Snippets:           map[string]interface{}{},
		TimeoutSeconds:     int(normalized.Timeout.Seconds()),
		HookTimeoutSeconds: hookTimeoutSeconds,
		DryRun:             normalized.DryRun,
	}

	if normalized.Agent == AgentClaude || normalized.Agent == AgentBoth {
		result.Commands[AgentClaude] = command
		result.Snippets[AgentClaude] = sessionStartEntry(AgentClaude, command, hookTimeoutSeconds)
	}
	if normalized.Agent == AgentCodex || normalized.Agent == AgentBoth {
		result.Commands[AgentCodex] = command
		result.Snippets[AgentCodex] = sessionStartEntry(AgentCodex, command, hookTimeoutSeconds)
	}

	scriptResult := FileResult{Path: normalized.ScriptPath}
	if !normalized.DryRun {
		if err := preflightHookConfigs(normalized); err != nil {
			return Result{}, err
		}
		changed, err := writeExecutableIfChanged(normalized.ScriptPath, []byte(SessionStartScript))
		if err != nil {
			return Result{}, err
		}
		scriptResult.Changed = changed
	}
	result.Script = scriptResult

	if !normalized.DryRun && (normalized.Agent == AgentClaude || normalized.Agent == AgentBoth) {
		fileResult, err := installHook(normalized.ClaudeConfig, normalized.ScriptPath, AgentClaude, command, hookTimeoutSeconds)
		if err != nil {
			return result, err
		}
		result.Configs[AgentClaude] = fileResult
	}
	if !normalized.DryRun && (normalized.Agent == AgentCodex || normalized.Agent == AgentBoth) {
		fileResult, err := installHook(normalized.CodexConfig, normalized.ScriptPath, AgentCodex, command, hookTimeoutSeconds)
		if err != nil {
			if result.Configs[AgentClaude].Changed {
				return result, fmt.Errorf("partial hookinstall commit: %s updated; %s failed: %w", AgentClaude, AgentCodex, err)
			}
			return result, err
		}
		result.Configs[AgentCodex] = fileResult
		if fileResult.Changed {
			result.Notes = append(result.Notes, CodexRetrustNote)
		}
	}
	return result, nil
}

// uninstallSpec matches every AMQ-owned SessionStart entry for both the
// removal edit and the dry-run scan.
func uninstallSpec() hookfile.Spec {
	return hookfile.Spec{Event: "SessionStart", Marker: amqOwnedCommandPrefix, Match: isAMQOwnedCommand}
}

// Uninstall removes every AMQ-owned SessionStart entry from the selected
// configs: current, legacy and stale forms, alone or in a mixed group. Every
// other byte of each file stays. All selected files pass the writer's own
// check before the first edit, so --agent both never stops half way on a
// file it cannot parse. A missing file and a file without an owned entry
// are not written and report Changed false. DryRun writes nothing and
// reports Changed as what the real run would change.
func Uninstall(opts UninstallOptions) (UninstallResult, error) {
	agent, claudeConfig, codexConfig, err := normalizeAgentConfigs(opts.Agent, opts.ClaudeConfig, opts.CodexConfig)
	if err != nil {
		return UninstallResult{}, err
	}
	result := UninstallResult{
		Agent:   agent,
		Configs: map[string]FileResult{},
		DryRun:  opts.DryRun,
		Notes:   []string{ScriptKeptNote},
	}
	if err := preflightHookConfigs(Options{Agent: agent, ClaudeConfig: claudeConfig, CodexConfig: codexConfig}); err != nil {
		return UninstallResult{}, err
	}
	targets := []struct {
		agent string
		path  string
	}{}
	if agent == AgentClaude || agent == AgentBoth {
		targets = append(targets, struct {
			agent string
			path  string
		}{AgentClaude, claudeConfig})
	}
	if agent == AgentCodex || agent == AgentBoth {
		targets = append(targets, struct {
			agent string
			path  string
		}{AgentCodex, codexConfig})
	}
	for _, target := range targets {
		fileResult := FileResult{Path: target.path}
		if opts.DryRun {
			commands, err := hookfile.InstalledCommands(target.path, uninstallSpec())
			if err != nil {
				return result, err
			}
			fileResult.Changed = len(commands) > 0
		} else {
			created, err := readCreatedContainers(target.path)
			if err != nil {
				return result, err
			}
			changed, err := hookfile.Edit(target.path, nil, hookfile.RemoveCreatedContainersEdit(uninstallSpec(), created))
			if err != nil {
				if target.agent == AgentCodex && result.Configs[AgentClaude].Changed {
					return result, fmt.Errorf("partial hookinstall uninstall: %s updated; %s failed: %w", AgentClaude, AgentCodex, err)
				}
				return result, err
			}
			if changed {
				clearCreatedContainers(target.path)
			}
			fileResult.Changed = changed
		}
		result.Configs[target.agent] = fileResult
	}
	return result, nil
}

// normalizeAgentConfigs resolves the agent selection and the two config
// paths shared by Install and Uninstall.
func normalizeAgentConfigs(agent, claudeConfig, codexConfig string) (string, string, string, error) {
	switch agent {
	case "", AgentBoth:
		agent = AgentBoth
	case AgentClaude, AgentCodex:
	default:
		return "", "", "", fmt.Errorf("--agent must be one of %s, %s, %s", AgentClaude, AgentCodex, AgentBoth)
	}
	var err error
	if claudeConfig == "" {
		claudeConfig, err = DefaultClaudeConfig()
		if err != nil {
			return "", "", "", err
		}
	}
	claudeConfig, err = absPath(claudeConfig)
	if err != nil {
		return "", "", "", fmt.Errorf("resolve Claude config: %w", err)
	}
	if codexConfig == "" {
		codexConfig, err = DefaultCodexConfig()
		if err != nil {
			return "", "", "", err
		}
	}
	codexConfig, err = absPath(codexConfig)
	if err != nil {
		return "", "", "", fmt.Errorf("resolve Codex config: %w", err)
	}
	return agent, claudeConfig, codexConfig, nil
}

// preflightHookConfigs refuses, before any write, a config the settings
// writer would refuse, with the writer's own check.
func preflightHookConfigs(opts Options) error {
	if opts.Agent == AgentClaude || opts.Agent == AgentBoth {
		if err := hookfile.Check(opts.ClaudeConfig, "SessionStart"); err != nil {
			return err
		}
	}
	if opts.Agent == AgentCodex || opts.Agent == AgentBoth {
		if err := hookfile.Check(opts.CodexConfig, "SessionStart"); err != nil {
			return err
		}
	}
	return nil
}

func NormalizeOptions(opts Options) (Options, error) {
	agent, claudeConfig, codexConfig, err := normalizeAgentConfigs(opts.Agent, opts.ClaudeConfig, opts.CodexConfig)
	if err != nil {
		return Options{}, err
	}
	opts.Agent = agent
	opts.ClaudeConfig = claudeConfig
	opts.CodexConfig = codexConfig

	if opts.ScriptPath == "" {
		path, err := defaultScriptPath()
		if err != nil {
			return Options{}, err
		}
		opts.ScriptPath = path
	}
	scriptPath, err := absPath(opts.ScriptPath)
	if err != nil {
		return Options{}, fmt.Errorf("resolve script path: %w", err)
	}
	opts.ScriptPath = scriptPath

	if opts.BinaryPath == "" {
		return Options{}, errors.New("binary path is required")
	}
	binaryPath, err := resolveExecutable(opts.BinaryPath)
	if err != nil {
		return Options{}, fmt.Errorf("resolve binary path: %w", err)
	}
	opts.BinaryPath = binaryPath

	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.Timeout < time.Second {
		return Options{}, errors.New("--timeout must be at least 1s")
	}
	return opts, nil
}

// installHook makes the hook for scriptPath the only owned SessionStart
// entry of the config at path, through the one locked settings writer,
// which edits the file's bytes in place: other content is kept as it is
// and no backup is needed. The entry replaces every owned hook for
// scriptPath and every owned hook whose script is gone; an owned hook it
// cannot read, or one for another script that exists, stays, except a
// byte-identical second copy of an owned group, which is removed.
func installHook(path, scriptPath, agent, command string, hookTimeoutSeconds int) (FileResult, error) {
	hook := hookfile.CommandHook{
		Event:   "SessionStart",
		Matcher: sessionStartMatcher,
		Marker:  amqOwnedCommandPrefix,
		Command: command,
		Timeout: hookTimeoutSeconds,
		Async:   agent == AgentClaude,
		Owns:    ownsForScript(scriptPath),
	}
	changed, created, err := hookfile.InstallCommandHooksCreated(path, hook)
	if err != nil {
		return FileResult{}, err
	}
	if changed {
		// The record is the only witness uninstall has for who created an
		// empty container, so it is written only on a real install: a
		// keep-as-is entry created nothing new.
		recordCreatedContainers(path, created)
	}
	return FileResult{Path: path, Changed: changed}, nil
}

// ownsForScript reports the owned SessionStart commands an install for
// scriptPath replaces: the ones for scriptPath, and the ones whose script
// does not exist (classifyHook's stale rule).
func ownsForScript(scriptPath string) func(command string) bool {
	return func(command string) bool {
		class := classifyHook(map[string]interface{}{"command": command})
		return class.scriptPath != "" && (class.scriptPath == scriptPath || class.stale)
	}
}

func sameJSON(a, b interface{}) bool {
	left, err := json.Marshal(a)
	if err != nil {
		return false
	}
	right, err := json.Marshal(b)
	return err == nil && bytes.Equal(left, right)
}

// sessionStartMatcher names the sources reattach acts on. clear and compact
// keep the same terminal and wake, so they start nothing.
const sessionStartMatcher = "startup|resume|fork"

// sessionStartEntry renders the SessionStart group the installer owns.
// Claude runs it async: the hook prints only {}, so it delivers nothing to
// the model and no session start waits for reattach. Codex stays sync,
// bounded by the hook timeout.
func sessionStartEntry(agent, command string, hookTimeoutSeconds int) map[string]interface{} {
	hook := map[string]interface{}{
		"type":    "command",
		"command": command,
		"timeout": hookTimeoutSeconds,
	}
	if agent == AgentClaude {
		hook["async"] = true
	}
	return map[string]interface{}{
		"matcher": sessionStartMatcher,
		"hooks":   []interface{}{hook},
	}
}

// hookTimeoutSecondsFor gives the harness timeout: the script's own reattach
// bound plus room for it to log and exit.
func hookTimeoutSecondsFor(timeout time.Duration) int {
	return int(timeout.Seconds()) + 5
}

// isAMQOwnedCommand reports whether a SessionStart hook command was written by
// the AMQ keepalive installer, by detecting the AMQ_KEEPALIVE_BIN= env prefix
// that buildHookCommand stamps on every command it emits. The prefix is
// matched at the start of the command so a foreign hook that merely echoes the
// env var name (e.g. `echo AMQ_KEEPALIVE_BIN=x`) is not misclassified as owned.
func isAMQOwnedCommand(command string) bool {
	return strings.HasPrefix(strings.TrimSpace(command), amqOwnedCommandPrefix)
}

// hookClass is the shared classification of a single hook command used by both
// the installer (ownsForScript) and the read-only doctor scans so the two never
// disagree. owned is true for AMQ-written commands; scriptPath is the parsed
// installed script path (empty when the command could not be parsed); stale is
// true only when the path parsed and the script does not exist on disk. An
// owned command that cannot be parsed is NOT stale: install and doctor never
// delete or report what they cannot read.
type hookClass struct {
	owned      bool
	scriptPath string
	stale      bool
}

// classifyHook inspects a single hook object and returns its classification.
// It is the single source of truth for ownership, path extraction, and
// staleness shared by the installer (ownsForScript) and the doctor scans.
func classifyHook(hookObj map[string]interface{}) hookClass {
	command := strings.TrimSpace(fmt.Sprint(hookObj["command"]))
	if !isAMQOwnedCommand(command) {
		return hookClass{}
	}
	scriptPath, ok := scriptPathFromAMQCommand(command)
	if !ok || scriptPath == "" {
		// Owned but unparseable: preserve, do not report stale.
		return hookClass{owned: true}
	}
	_, err := os.Stat(scriptPath)
	stale := os.IsNotExist(err)
	// An unreadable path (e.g. EACCES) is not stale: unreadable is not the
	// same as missing, so we do not prune or report it.
	return hookClass{owned: true, scriptPath: scriptPath, stale: stale}
}

// scriptPathFromAMQCommand extracts the installed script path from an AMQ-owned
// SessionStart hook command. Two fixed layouts of three single-quoted tokens
// parse: the gated form buildHookCommand emits,
// AMQ_KEEPALIVE_BIN=<q> AMQ_KEEPALIVE_TIMEOUT_SECONDS=<q><hookGate><q><hookGateTail>,
// and the older ungated form AMQ_KEEPALIVE_BIN=<q> AMQ_KEEPALIVE_TIMEOUT_SECONDS=<q> <q>
// that existing installs still carry. The third token is the script path.
// This is a forward decoder: it consumes one single-quoted token at a time
// (decoding the 4-byte escaped-quote sequence that hookfile.ShellQuote emits for an
// embedded quote) and requires the exact separators between them. Any other
// shape is not parseable. Returns the unescaped path and true on success;
// false (without dropping anything) otherwise.
func scriptPathFromAMQCommand(command string) (string, bool) {
	parsed, ok := parseHookCommand(command)
	return parsed.ScriptPath, ok
}

// hookCommand is an AMQ-owned SessionStart hook command read back into the
// values buildHookCommand (or an older installer) wrote. Command is the
// command string itself.
type hookCommand struct {
	Command    string
	BinaryPath string
	ScriptPath string
	Timeout    time.Duration
}

// parseHookCommand decodes the fixed layout described at
// scriptPathFromAMQCommand.
func parseHookCommand(command string) (hookCommand, bool) {
	s := command
	// Token 1: AMQ_KEEPALIVE_BIN=<quoted>, then a space.
	rest, ok := strings.CutPrefix(s, amqOwnedCommandPrefix)
	if !ok {
		return hookCommand{}, false
	}
	token1, rest, ok := shellUnquoteToken(rest)
	if !ok || token1 == "" {
		return hookCommand{}, false
	}
	rest, ok = consumeSingleSpace(rest)
	if !ok {
		return hookCommand{}, false
	}
	// Token 2: AMQ_KEEPALIVE_TIMEOUT_SECONDS=<quoted>. The prefix must be
	// present exactly (CutPrefix, not TrimPrefix) and the decoded token must be
	// all digits, because buildHookCommand emits a quoted integer.
	rest, ok = strings.CutPrefix(rest, "AMQ_KEEPALIVE_TIMEOUT_SECONDS=")
	if !ok {
		return hookCommand{}, false
	}
	timeoutToken, rest, ok := shellUnquoteToken(rest)
	if !ok || timeoutToken == "" {
		return hookCommand{}, false
	}
	if !isAllDigits(timeoutToken) {
		return hookCommand{}, false
	}
	// The gated form follows with hookGate; the older ungated form with one
	// space. Either way token 3, the script path, comes next.
	gated := false
	if after, candidate := strings.CutPrefix(rest, hookGate); candidate {
		rest, gated = after, true
	} else if after, legacy := strings.CutPrefix(rest, hookGateLegacy); legacy {
		rest, gated = after, true
	} else if rest, ok = consumeSingleSpace(rest); !ok {
		return hookCommand{}, false
	}
	path, left, ok := shellUnquoteToken(rest)
	if !ok {
		return hookCommand{}, false
	}
	if gated {
		if left != hookGateTail {
			return hookCommand{}, false
		}
	} else if strings.TrimSpace(left) != "" {
		// Leftover non-space bytes mean a 4th token: not parseable.
		return hookCommand{}, false
	}
	seconds, err := strconv.Atoi(timeoutToken)
	if err != nil {
		return hookCommand{}, false
	}
	return hookCommand{Command: command, BinaryPath: token1, ScriptPath: path, Timeout: time.Duration(seconds) * time.Second}, true
}

// isAllDigits reports whether s is non-empty and consists only of ASCII digits,
// matching the shape buildHookCommand emits for the timeout (an int seconds
// value rendered by fmt.Sprintf("%d", ...)).
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// shellUnquoteToken consumes one single-quoted token from the start of s and
// returns its decoded value, the unconsumed remainder, and ok. It is the exact
// inverse of hookfile.ShellQuote, which produces a token of the form '<value>' where
// every embedded single quote is encoded as a 4-byte close-escape-reopen
// sequence: close the quote, a backslash-escaped quote, reopen the quote.
// Decoding therefore strips the outer quotes and replaces each such sequence
// with a literal single quote.
// ok is false if s does not begin with a complete, well-formed token.
func shellUnquoteToken(s string) (token, rest string, ok bool) {
	if len(s) == 0 || s[0] != '\'' {
		return "", s, false
	}
	// Find the closing quote that ends this token. A token is a run of
	// '<...>' segments joined by escaped-quote sequences; the token ends at the
	// first single quote that is not followed by the rest of an escape.
	i := 1
	for i < len(s) {
		if s[i] != '\'' {
			i++
			continue
		}
		// s[i] == quote. If this is the start of an escaped-quote sequence (close,
		// backslash, quote, reopen), skip the 4 bytes and continue inside the token.
		if i+3 < len(s) && s[i+1] == '\\' && s[i+2] == '\'' && s[i+3] == '\'' {
			i += 4
			continue
		}
		// This quote closes the token.
		break
	}
	if i >= len(s) {
		return "", s, false // unterminated quote
	}
	// s[1:i] is the raw token body; decode escaped-quote sequences back to
	// single quotes.
	raw := s[1:i]
	token = strings.ReplaceAll(raw, "'\\''", "'")
	return token, s[i+1:], true
}

// consumeSingleSpace consumes exactly one ASCII space from the start of s. It
// returns the remainder and ok; ok is false if s does not start with a space.
func consumeSingleSpace(s string) (rest string, ok bool) {
	if len(s) == 0 || s[0] != ' ' {
		return s, false
	}
	return s[1:], true
}

// StaleSessionStartHook describes an AMQ-owned SessionStart hook command whose
// script path does not exist. It is used by amq doctor to flag dead hooks.
type StaleSessionStartHook struct {
	ConfigPath string `json:"config_path"`
	Agent      string `json:"agent"`
	ScriptPath string `json:"script_path"`
}

// StaleSessionStartHooks scans a Claude or Codex hook config file for AMQ-owned
// SessionStart hook commands whose script path does not exist. It does not
// modify the file. Returns one entry per stale hook. Uses classifyHook so it
// agrees with the installer. Owned hooks that cannot be parsed are
// not reported (they are preserved, not stale).
func StaleSessionStartHooks(configPath, agent string) ([]StaleSessionStartHook, error) {
	doc, err := loadJSONObject(configPath)
	if err != nil {
		return nil, err
	}
	hooks, ok := doc["hooks"].(map[string]interface{})
	if !ok {
		return nil, nil
	}
	sessionStart, ok := hooks["SessionStart"].([]interface{})
	if !ok {
		return nil, nil
	}
	var stale []StaleSessionStartHook
	for _, entry := range sessionStart {
		obj, ok := entry.(map[string]interface{})
		if !ok {
			continue
		}
		for _, hook := range interfaceArray(obj["hooks"]) {
			hookObj, ok := hook.(map[string]interface{})
			if !ok {
				continue
			}
			class := classifyHook(hookObj)
			if class.owned && class.stale {
				stale = append(stale, StaleSessionStartHook{
					ConfigPath: configPath,
					Agent:      agent,
					ScriptPath: class.scriptPath,
				})
			}
		}
	}
	return stale, nil
}

// OutdatedSessionStartHook is an AMQ-owned SessionStart hook that a rerun of
// install-hook rewrites. Reason is "old form" when its group differs from what
// this version writes for the same binary, script and timeout (an ungated
// command, another matcher or timeout, a missing async, or a group shared
// with other hooks), and "duplicate" when more than one owned hook names the
// same script.
type OutdatedSessionStartHook struct {
	ConfigPath string `json:"config_path"`
	Agent      string `json:"agent"`
	ScriptPath string `json:"script_path"`
	Reason     string `json:"reason"`
}

// OutdatedSessionStartHooks scans a Claude or Codex hook config, read-only,
// for live AMQ-owned SessionStart hooks that are not in the current form. It
// reports one entry per script. Stale hooks are StaleSessionStartHooks' to
// report, and unparseable ones are left alone.
func OutdatedSessionStartHooks(configPath, agent string) ([]OutdatedSessionStartHook, error) {
	doc, err := loadJSONObject(configPath)
	if err != nil {
		return nil, err
	}
	hooks, _ := doc["hooks"].(map[string]interface{})
	sessionStart, _ := hooks["SessionStart"].([]interface{})
	type finding struct {
		count   int
		current bool
	}
	found := map[string]*finding{}
	var order []string
	for _, entry := range sessionStart {
		obj, ok := entry.(map[string]interface{})
		if !ok {
			continue
		}
		for _, hook := range interfaceArray(obj["hooks"]) {
			hookObj, ok := hook.(map[string]interface{})
			if !ok {
				continue
			}
			class := classifyHook(hookObj)
			if !class.owned || class.scriptPath == "" || class.stale {
				continue
			}
			parsed, _ := parseHookCommand(strings.TrimSpace(fmt.Sprint(hookObj["command"])))
			want := sessionStartEntry(agent, buildHookCommand(parsed.BinaryPath, parsed.ScriptPath, parsed.Timeout), hookTimeoutSecondsFor(parsed.Timeout))
			f := found[parsed.ScriptPath]
			if f == nil {
				f = &finding{}
				found[parsed.ScriptPath] = f
				order = append(order, parsed.ScriptPath)
			}
			f.count++
			f.current = sameJSON(obj, want)
		}
	}
	var outdated []OutdatedSessionStartHook
	for _, script := range order {
		f := found[script]
		reason := ""
		switch {
		case f.count > 1:
			reason = "duplicate"
		case !f.current:
			reason = "old form"
		default:
			continue
		}
		outdated = append(outdated, OutdatedSessionStartHook{ConfigPath: configPath, Agent: agent, ScriptPath: script, Reason: reason})
	}
	return outdated, nil
}

func loadJSONObject(path string) (map[string]interface{}, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]interface{}{}, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]interface{}{}, nil
	}
	var doc map[string]interface{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("parse %s: trailing JSON value", path)
		}
		return nil, fmt.Errorf("parse %s: trailing JSON: %w", path, err)
	}
	if doc == nil {
		doc = map[string]interface{}{}
	}
	return doc, nil
}

func writeExecutableIfChanged(path string, data []byte) (bool, error) {
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
		return false, os.Chmod(path, 0o755)
	} else if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	return true, writeFileAtomic(path, data, 0o755)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".amq-keepalive-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func interfaceArray(raw interface{}) []interface{} {
	if values, ok := raw.([]interface{}); ok {
		return values
	}
	return []interface{}{}
}

// hookGate sits between the timeout assignment and the quoted script path.
// It repeats the script's own early exits in sh: no terminal target, or no
// handle for reattach (Me comes only from AM_ME or the override, never from
// .amqrc). A session that fails it starts only the harness shell; one that
// passes replaces the shell with the script.
const (
	hookGate     = `; export AMQ_KEEPALIVE_BIN AMQ_KEEPALIVE_TIMEOUT_SECONDS; [ "${AMQ_KEEPALIVE_DISABLED-}" != 1 ] && [ -n "${CMUX_SURFACE_ID-}${AMQ_KEEPALIVE_TARGET-}" ] && [ -n "${AM_ME-}${AMQ_KEEPALIVE_ME-}" ] && exec `
	hookGateTail = `; echo '{}'`
	// hookGateLegacy keeps the prior enabled-only command recognizable by
	// uninstall and by the reinstall that adds the disable test.
	hookGateLegacy = `; export AMQ_KEEPALIVE_BIN AMQ_KEEPALIVE_TIMEOUT_SECONDS; [ -n "${CMUX_SURFACE_ID-}${AMQ_KEEPALIVE_TARGET-}" ] && [ -n "${AM_ME-}${AMQ_KEEPALIVE_ME-}" ] && exec `
)

func buildHookCommand(binaryPath, scriptPath string, timeout time.Duration) string {
	return amqOwnedCommandPrefix + hookfile.ShellQuote(binaryPath) +
		" AMQ_KEEPALIVE_TIMEOUT_SECONDS=" + hookfile.ShellQuote(strconv.Itoa(int(timeout.Seconds()))) +
		hookGate + hookfile.ShellQuote(scriptPath) + hookGateTail
}

func resolveExecutable(path string) (string, error) {
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	resolved, err := exec.LookPath(path)
	if err != nil {
		return "", err
	}
	return absPath(resolved)
}

func absPath(path string) (string, error) {
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	return filepath.Abs(path)
}
