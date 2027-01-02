//go:build darwin || linux

package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/pelletier/go-toml/v2"
)

// The Codex approval guard. Codex runs PermissionRequest just before it
// shows an approval prompt, and the receiver opens the dialog marker, so the
// wake holds its doorbell while the prompt shows. Only a turn or session
// event closes it: Stop, Interrupt, UserPromptSubmit, SessionStart or
// SessionEnd. A PostToolUse cannot close it: Codex gives a prompt no call
// token, and a parallel call that Codex allowed without asking emits no
// PermissionRequest while its PostToolUse can carry the same tool and input
// as the call still waiting. A doorbell due mid-turn after an approval
// waits for the turn's end.

// codexDialogHookEvents are the events the installer wires, closes first so
// an install that stops part way never leaves an open without its close.
var codexDialogHookEvents = []string{
	"Stop",
	"UserPromptSubmit",
	"Interrupt",
	"SessionStart",
	"SessionEnd",
	"PermissionRequest",
}

// codexDialogHookCommand is the command one Codex hook runs under the user's
// $SHELL -c. Without AM_ME, the receiver can find the seat only through the
// codex-threads identity store, so with neither the gate starts nothing. A close
// with AM_ME also skips when the agent directory holds no marker. A submit
// has no marker gate and passes its host pid for the macOS submit stamp. Exit 2
// means something to Codex on several events, so the shell stays as the parent
// and ends in || true; there is no exec.
func codexDialogHookCommand(bin, store, verb string) string {
	gate := ""
	if verb == "close" {
		gate = `[ -n "${AM_ME-}" ] && ` + dialogguard.NoMarkerTest + ` && exit 0; `
	}
	gate += `[ -n "${AM_ME-}" ] || [ -d ` + hookfile.ShellQuote(store) + ` ] || exit 0; `
	flags := ""
	if verb == "submit" {
		flags = `--host-pid "$PPID" `
	}
	return wakeDialogHookMarker + gate +
		hookfile.GuardAbsentBinary(bin, "", "--no-update-check wake dialog --harness codex "+flags+verb) + " || true"
}

// codexDialogHookBinRe reads the binary back from codexDialogHookCommand.
var codexDialogHookBinRe = regexp.MustCompile(`(?:; |\|\| )'((?:[^']|'\\'')*)' --no-update-check wake dialog --harness codex (?:--host-pid "\$PPID" )?(?:open|close|submit) \|\| true$`)

const codexDialogHookLabel = "AMQ approval guard"

func codexDialogHooks(bin, store string) []hookfile.CommandHook {
	hooks := make([]hookfile.CommandHook, 0, len(codexDialogHookEvents))
	for _, event := range codexDialogHookEvents {
		verb := "close"
		if event == "PermissionRequest" {
			verb = "open"
		} else if event == "UserPromptSubmit" && runtime.GOOS == "darwin" {
			verb = "submit"
		}
		hook := hookfile.CommandHook{Event: event, Marker: wakeDialogHookMarker, StatusMessage: codexDialogHookLabel, Command: codexDialogHookCommand(bin, store, verb), Timeout: 5}
		switch event {
		case "SessionStart":
			hook.Matcher = "startup|resume|clear"
		case "Interrupt", "SessionEnd":
			// Codex bounds Interrupt hooks to 1-3 s; SessionEnd delays exit.
			hook.Timeout = 1
		}
		hooks = append(hooks, hook)
	}
	return hooks
}

// codexDialogStore is the codex-threads identity directory the gate tests.
func codexDialogStore() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return harnessidentity.CodexCurrentDir(home), nil
}

// adoptCodexHookIdentity gives a Codex hook with no AM_* the identity AMQ
// recorded for its thread. The thread is the hook input's session_id. The
// environment's CODEX_THREAD_ID does not name it: Codex gives its hooks
// none, and a Codex that was started from a Codex shell tool inherits its
// parent's. So amq adopts no thread identity before a hook receiver runs
// (isCodexHookReceiver), and AM_* here are the process's own pins. A
// recorded identity that cannot be used is an error, so the receiver does
// nothing.
func adoptCodexHookIdentity(sessionID string) error {
	for _, key := range identityEnvKeys {
		if _, present := os.LookupEnv(key); present {
			return nil
		}
	}
	if !harnessidentity.ValidCodexThread(sessionID) {
		return nil
	}
	if err := os.Setenv("CODEX_THREAD_ID", sessionID); err != nil {
		return err
	}
	return adoptCodexThreadIdentity()
}

// writeTurnDialogMarker opens the hold of a Codex or Cursor guard, whose
// marker only a turn or session event removes. It records no tool_use_id,
// so no tool call's close can remove it. It never replaces a Codex Startup
// marker: a turn of an older daemon session could otherwise swap it for a
// marker that its own Stop then removes, while this launch's startup screen
// still shows. A Codex marker records its host, the Codex process that
// ran the hook, so the wake releases it once that process is gone.
func writeTurnDialogMarker(dirfd int, agentDir *wakeAgentDir, in wakeDialogHookInput, harness string) error {
	marker := wakeDialogMarker{
		Schema: 1, Event: in.Event, Harness: harness, Tool: in.Tool, TurnID: in.TurnID,
		SessionID: in.SessionID, OpenedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if harness == "cursor" {
		marker.TurnID = in.GenerationID
		raw, err := json.Marshal(marker)
		if err != nil {
			return err
		}
		return replaceWakeDialogMarkerUnlessAt(dirfd, agentDir, append(raw, '\n'), codexStartupMarkerBytes)
	}
	marker.Host = codexHookHost()
	// The turn's own read can be long, so it ends before the marker lock.
	approval := openCodexApproval(in, marker.OpenedAt)
	return updateWakeDialogMarkerUnlessAt(dirfd, agentDir, func(present []wakeDialogEntry) ([]byte, error) {
		marker.Approvals = codexApprovalsWith(present, approval)
		raw, err := json.Marshal(marker)
		return append(raw, '\n'), err
	}, codexStartupMarkerBytes)
}

// codexHookHost is the Codex process that ran this hook. Codex starts each
// hook as $SHELL -c, and the hook command keeps that shell as the parent of
// amq (it ends in || true), so the host is the second proven ancestor. With
// no proven second ancestor there is no host (codexMarkerWithoutHost).
func codexHookHost() *launch.HolderIdentity {
	if ancestors := wakeDialogAncestors(); len(ancestors) > 1 {
		return &ancestors[1]
	}
	return nil
}

// codexMarkerWithoutHost reports a Codex approval marker that records no
// host. The wake has no process to watch for it, so any stop, prompt or
// session event closes it, of any session and from Claude Code and Cursor
// too. A Codex Startup marker keeps its own release.
func codexMarkerWithoutHost(marker wakeDialogMarker) bool {
	return marker.Harness == launch.CodexProvider && marker.Event != wakeDialogStartupEvent && marker.Host == nil
}

// codexStartupMarkerBytes reports a Codex Startup marker.
func codexStartupMarkerBytes(raw []byte) bool {
	var marker wakeDialogMarker
	return json.Unmarshal(raw, &marker) == nil && marker.Event == wakeDialogStartupEvent && marker.Harness == launch.CodexProvider
}

// clearTurnDialogMarker removes the marker at a turn or session event. A
// tool call's PostToolUse (Codex) or postToolUse (Cursor) keeps it: neither
// harness ties a prompt to the call that completed. A Codex Startup marker
// closes only at a UserPromptSubmit of this launch (startupPromptOfLaunch):
// a Stop, Interrupt or session event can come from a daemon turn admitted
// before this terminal started, and a prompt from another client shows
// nothing about this terminal's startup screens.
func clearTurnDialogMarker(dirfd int, agentDir *wakeAgentDir, in wakeDialogHookInput) error {
	if in.Event == "PostToolUse" || in.Event == "postToolUse" {
		return nil
	}
	in.ToolUseID = ""
	var startupLaunch *launch.HolderIdentity
	err := removeWakeDialogMarkerIf(dirfd, agentDir, func(raw []byte) bool {
		var marker wakeDialogMarker
		if json.Unmarshal(raw, &marker) != nil {
			return true
		}
		switch {
		case marker.Event == wakeDialogStartupEvent && marker.Harness == launch.CodexProvider:
			if startupPromptOfLaunch(marker, in) {
				holder := *marker.Launch
				startupLaunch = &holder
				return true
			}
			return false
		case marker.Harness == "cursor":
			return cursorDialogCloseMatches(marker, in)
		}
		// A turn closes only a Codex marker of its own session: subagents
		// carry the root's session_id, so the main Stop still closes a
		// child's approval. A SessionStart from startup or resume closes any
		// Codex marker, so a new Codex ends an approval a crashed one left
		// open. Clear, compact and fork start inside a running Codex (/clear,
		// /fork), so they close only their own session's marker. A close with
		// empty input is the operator's and closes any turn marker; a Codex
		// Startup marker needs the close without --harness, or close-startup.
		// Any event closes a marker with no host (codexMarkerWithoutHost).
		return in.emptyInput || codexMarkerWithoutHost(marker) || marker.Harness == launch.CodexProvider && (marker.SessionID == "" ||
			marker.SessionID == in.SessionID ||
			in.Event == "SessionStart" && (in.Source == "" || in.Source == "startup" || in.Source == "resume"))
	})
	if err == nil && startupLaunch != nil {
		publishCodexLaunchThread(in.ownIdentity, in.SessionID, in.AgentID, in.AgentType, startupLaunch)
	}
	return err
}

// hasOwnHookIdentity reports whether the hook process carried its own AM_ROOT
// and AM_ME in its environment before any thread record adoption.
func hasOwnHookIdentity() bool {
	return strings.TrimSpace(os.Getenv(envRoot)) != "" && strings.TrimSpace(os.Getenv(envMe)) != ""
}

// publishCodexLaunchThread keeps the seat's Codex thread record pointing at
// the launch's live main thread. Both the Startup-release seam and the
// codex-prompt seam call this one function: it publishes only when ownIdentity
// is true (the hook carried its own authenticated AM_* identity, never an
// identity adopted from a thread record), refuses child/subagent threads (which
// carry agent_id or agent_type in Codex's UserPromptSubmit input), skips when
// the seat already points at thread, and proves the hook runs under the seat's
// launch (proof for Startup release, or the recorded Codex exec launch).
func publishCodexLaunchThread(ownIdentity bool, thread, agentID, agentType string, proof *launch.HolderIdentity) {
	if !ownIdentity || agentID != "" || agentType != "" || !harnessidentity.ValidCodexThread(thread) {
		return
	}
	id, err := validateRecordedIdentity(harnessidentity.IdentityFromEnv(os.Environ()), "this Codex seat's")
	if err != nil {
		return
	}
	if !codexThreadMayBe(thread, id.Root, id.Me) {
		return
	}
	cur, ok, err := harnessidentity.CodexHolder(id.Root, id.RootID, id.Me)
	if err != nil || (ok && cur == thread) {
		return
	}
	if proof != nil {
		if !launch.RunsUnderProcess(*proof) {
			return
		}
	} else if !runsUnderRecordedCodexExec(id) {
		return
	}
	codexHome, err := codexHomeDir()
	if err != nil {
		return
	}
	_ = harnessidentity.CodexPublish(harnessidentity.CodexRecord{
		Thread:     thread,
		CodexHome:  absPath(filepath.Clean(codexHome)),
		Root:       id.Root,
		BaseRoot:   id.BaseRoot,
		Session:    id.Session,
		Me:         id.Me,
		RootID:     id.RootID,
		BaseRootID: id.BaseRootID,
	})
}

func runsUnderRecordedCodexExec(id harnessidentity.Identity) bool {
	ancestors := launch.Ancestors()
	if len(ancestors) < 2 {
		return false
	}
	entries, err := harnessidentity.ExecList()
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.Current || entry.Record.Harness != launch.CodexProvider ||
			entry.Record.Me != id.Me || !fsq.SamePersistedTreeIdentity(entry.Record.RootID, id.RootID) {
			continue
		}
		holder := entry.Record.Holder
		if holder == ancestors[1] {
			return true
		}
		if len(ancestors) < 3 || holder != ancestors[2] {
			continue
		}
		process := inspectCodexNamingProcess(holder.PID)
		if !process.Running || process.StartToken != holder.ProcessStart || process.BootID != holder.BootID {
			continue
		}
		executable := process.ExecutablePath
		if executable == "" {
			executable = process.Executable
		}
		// Older Node without process.execve and Volta keep the recorded launcher
		// above the native Codex child. No other holder proves this position.
		if name := filepath.Base(executable); name == "node" || name == "nodejs" || name == "volta-shim" {
			return true
		}
	}
	return false
}

// startupPromptOfLaunch reports a UserPromptSubmit typed in the launch a
// Codex Startup marker records: the hook's identity came from its own
// environment, not adopted through a thread record, and the hook runs under
// the marker's launch process with its start time. An embedded Codex runs
// hooks as its own children; any other client's hook does not match, and
// the hold stays.
func startupPromptOfLaunch(marker wakeDialogMarker, in wakeDialogHookInput) bool {
	return in.Event == "UserPromptSubmit" && in.ownIdentity &&
		marker.Launch != nil && launch.RunsUnderProcess(*marker.Launch)
}

// codexHooksPath is the user hooks file Codex reads: $CODEX_HOME/hooks.json.
func codexHooksPath() (string, error) {
	codexHome, err := codexHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(absPath(filepath.Clean(codexHome)), "hooks.json"), nil
}

// codexHookTrustNote is printed after every Codex install: Codex skips a new
// or changed hook until the person trusts it.
const codexHookTrustNote = "Codex runs the new hooks only after you trust them: open /hooks in Codex and trust\n" +
	"the entries named \"" + codexDialogHookLabel + "\" (or choose \"Trust all and continue\" at the next start).\n"

// installCodexDialogHook writes the Codex entries after the person's own,
// so the trust keys of their hooks do not move.
func installCodexDialogHook(bin string, dryRun bool) error {
	store, err := codexDialogStore()
	if err != nil {
		return fmt.Errorf("resolve home for the Codex dialog hook: %w", err)
	}
	hooks := codexDialogHooks(bin, store)
	if dryRun {
		return printDialogHooks(hooks)
	}
	path, err := codexHooksPath()
	if err != nil {
		return err
	}
	if _, err := hookfile.InstallCommandHooksAt(path, hooks); err != nil {
		return err
	}
	return writeStdout("dialog hook installed in %s\n%s", path, codexHookTrustNote)
}

func uninstallCodexDialogHook() error {
	path, err := codexHooksPath()
	if err != nil {
		return err
	}
	if err := hookfile.UninstallCommandHooksAt(path, wakeDialogHookMarker, codexDialogHookEvents); err != nil {
		return err
	}
	return writeStdout("dialog hook removed from %s\n", path)
}

// codexRequirementsPath is the system requirements file of Codex on Unix.
var codexRequirementsPath = "/etc/codex/requirements.toml"

// checkCodexDialogHook reports, read only, why the Codex approval guard
// would not run: user hooks turned off, entries missing, a missing binary or
// a stale form (command, matcher, timeout, or async), or entries Codex skips: not
// trusted as they are now, or disabled in /hooks. It reads the user layer and
// the system requirements only.
func checkCodexDialogHook() (result doctorCheck, present bool) {
	path, err := codexHooksPath()
	if err != nil {
		return doctorCheck{}, false
	}
	codexHome := filepath.Dir(path)
	if info, err := os.Stat(codexHome); err != nil || !info.IsDir() {
		return doctorCheck{}, false
	}
	check := doctorCheck{Name: "Codex dialog hook", Status: "warn"}
	var config struct {
		Features map[string]any `toml:"features"`
		Hooks    struct {
			State map[string]struct {
				TrustedHash string `toml:"trusted_hash"`
				Enabled     *bool  `toml:"enabled"`
			} `toml:"state"`
		} `toml:"hooks"`
	}
	configPath := filepath.Join(codexHome, "config.toml")
	configErr := readCodexDialogTOML(configPath, &config)
	var reqs struct {
		AllowManagedHooksOnly bool           `toml:"allow_managed_hooks_only"`
		Features              map[string]any `toml:"features"`
	}
	requirementsErr := readCodexDialogTOML(codexRequirementsPath, &reqs)
	noticeErr, noticePath := configErr, configPath
	if noticeErr == nil && requirementsErr != nil {
		noticeErr, noticePath = requirementsErr, codexRequirementsPath
	}
	defer func() {
		if noticeErr != nil {
			result.dialogHookReadErr = &dialogHookConfigError{dialogHookErrorCause(noticeErr)}
			result.dialogHookReadPath = noticePath
		}
	}()
	if config.Features["hooks"] == false || config.Features["codex_hooks"] == false || reqs.Features["hooks"] == false || reqs.AllowManagedHooksOnly {
		check.Message = "Codex runs no user hooks (features.hooks = false or allow_managed_hooks_only), so a wake doorbell can answer a Codex approval prompt"
		return check, true
	}
	store, err := codexDialogStore()
	if err != nil {
		return doctorCheck{}, false
	}
	entries, err := readCodexHookEntries(path)
	if err != nil {
		check.Message = err.Error()
		check.dialogHookReadErr = dialogHookErrorCause(err)
		return check, true
	}
	remedy := "remedy: amq wake install-dialog-hook --harness codex"
	var missing []string
	for _, event := range codexDialogHookEvents {
		if len(entries[event]) == 0 {
			missing = append(missing, event)
		}
	}
	switch {
	case len(missing) == len(codexDialogHookEvents):
		check.Message = "not installed: a wake doorbell can answer a Codex approval prompt; " + remedy
		check.dialogHookNeedsInstall = true
		return check, true
	case len(missing) > 0:
		check.Message = fmt.Sprintf("partly installed, missing %s; %s", strings.Join(missing, ", "), remedy)
		check.dialogHookNeedsInstall = true
		return check, true
	}
	var untrusted []string
	for _, event := range codexDialogHookEvents {
		eventTrusted := true
		for _, entry := range entries[event] {
			match := codexDialogHookBinRe.FindStringSubmatch(entry.Command)
			if match == nil {
				check.Message = fmt.Sprintf("stale form on %s; %s", event, remedy)
				check.dialogHookNeedsInstall = true
				return check, true
			}
			bin := strings.ReplaceAll(match[1], `'\''`, `'`)
			if _, err := os.Stat(bin); err != nil {
				check.Message = fmt.Sprintf("the hook runs a missing amq binary %s; %s", bin, remedy)
				check.dialogHookNeedsInstall = true
				return check, true
			}
			want := codexDialogHooks(bin, store)
			current := want[slices.IndexFunc(want, func(h hookfile.CommandHook) bool { return h.Event == event })]
			commandCurrent := entry.Command == current.Command
			if event == "UserPromptSubmit" {
				// The pre-submit close form still guards approvals. It writes no
				// stamp, so warning would disable the guard without gaining one.
				commandCurrent = commandCurrent || entry.Command == codexDialogHookCommand(bin, store, "close")
			}
			// An async open would let the prompt show before the marker.
			if !commandCurrent || entry.Matcher != current.Matcher || entry.Timeout != current.Timeout || entry.Async {
				check.Message = fmt.Sprintf("stale form on %s (command, matcher, timeout or async); %s", event, remedy)
				check.dialogHookNeedsInstall = true
				return check, true
			}
			state := config.Hooks.State[entry.key(path, event)]
			if state.Enabled != nil && !*state.Enabled {
				check.Message = fmt.Sprintf("the %s entry is disabled in Codex /hooks, so Codex skips it; enable it in /hooks", event)
				return check, true
			}
			if state.TrustedHash != entry.hash(event) {
				eventTrusted = false
			}
		}
		if !eventTrusted {
			untrusted = append(untrusted, event)
		}
	}
	if len(untrusted) != 0 {
		check.Message = fmt.Sprintf("Codex skips untrusted hooks for %s; in /hooks, review and trust %q or %q whose command starts with %s", strings.Join(untrusted, ", "), codexDialogHookLabel, "Unnamed hook", strings.TrimSpace(wakeDialogHookMarker))
		return check, true
	}
	check.Status = "ok"
	check.Message = "installed"
	return check, true
}

func readCodexDialogTOML(path string, out any) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	decodeErr := toml.Unmarshal(raw, out)
	if decodeErr == nil {
		return nil
	}
	// The same bytes decode into a plain map only when the syntax is valid.
	var plain map[string]any
	if toml.Unmarshal(raw, &plain) != nil {
		return errors.New("settings is not valid TOML")
	}
	return errors.New("settings has a value of the wrong type")
}

// codexHookEntry is one marked handler of the Codex hooks file, with the
// fields Codex hashes for trust. Timeout is -1 when the file sets none.
type codexHookEntry struct {
	group, handler    int
	matcherSet        bool
	Matcher           string
	Command           string
	Timeout           int
	Async             bool
	StatusMessage     *string
	AdditionalContext *int
}

// readCodexHookEntries reads the AMQ_DIALOG_HOOK handlers of path by event.
func readCodexHookEntries(path string) (map[string][]codexHookEntry, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	type hookGroup struct {
		Matcher *string `json:"matcher"`
		Hooks   []struct {
			Command           string  `json:"command"`
			Timeout           *int    `json:"timeout"`
			Async             bool    `json:"async"`
			StatusMessage     *string `json:"statusMessage"`
			AdditionalContext *int    `json:"additionalContextLimit"`
		} `json:"hooks"`
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return nil, fmt.Errorf("settings %s: %w", path, errors.New("settings has the wrong type"))
		}
		return nil, fmt.Errorf("settings %s: %w", path, err)
	}
	var rawEvents map[string]json.RawMessage
	if rawHooks, ok := top["hooks"]; ok && string(rawHooks) != "null" {
		if err := json.Unmarshal(rawHooks, &rawEvents); err != nil {
			return nil, fmt.Errorf("settings %s: %w", path, errors.New("hooks is not an object"))
		}
	}
	events := make([]string, 0, len(rawEvents))
	for event := range rawEvents {
		events = append(events, event)
	}
	slices.Sort(events)
	out := map[string][]codexHookEntry{}
	for _, event := range events {
		var groups []hookGroup
		if err := json.Unmarshal(rawEvents[event], &groups); err != nil {
			return nil, fmt.Errorf("settings %s: %w", path, fmt.Errorf("hooks.%s has the wrong type", event))
		}
		for g, group := range groups {
			for h, hook := range group.Hooks {
				if !strings.HasPrefix(hook.Command, wakeDialogHookMarker) {
					continue
				}
				e := codexHookEntry{group: g, handler: h, Command: hook.Command, Async: hook.Async,
					StatusMessage: hook.StatusMessage, AdditionalContext: hook.AdditionalContext, Timeout: -1}
				if group.Matcher != nil {
					e.matcherSet, e.Matcher = true, *group.Matcher
				}
				if hook.Timeout != nil {
					e.Timeout = *hook.Timeout
				}
				out[event] = append(out[event], e)
			}
		}
	}
	return out, nil
}

// key is the hooks.state key Codex stores this handler's trust under.
func (e codexHookEntry) key(path, event string) string {
	return fmt.Sprintf("%s:%s:%d:%d", path, snakeEvent(event), e.group, e.handler)
}

// hash is the trust hash Codex computes for this handler (codex-rs
// hooks/src/engine/discovery.rs hook_hash, config/src/fingerprint.rs): the
// SHA-256 of the sorted, compact JSON of the event label, the matcher where
// the event honors one, and the normalized command handler.
func (e codexHookEntry) hash(event string) string {
	timeout := e.Timeout
	switch {
	case event == "SessionEnd" || event == "Interrupt":
		if timeout < 0 {
			timeout = 1
		}
		timeout = min(max(timeout, 1), 3)
	case timeout < 0:
		timeout = 600
	default:
		timeout = max(timeout, 1)
	}
	handler := map[string]any{"type": "command", "command": e.Command, "async": e.Async, "timeout": timeout}
	if e.StatusMessage != nil {
		handler["statusMessage"] = *e.StatusMessage
	}
	switch event {
	case "PreToolUse", "PostToolUse", "SessionStart", "UserPromptSubmit", "SubagentStart":
		if e.AdditionalContext != nil && *e.AdditionalContext != 2500 {
			handler["additionalContextLimit"] = *e.AdditionalContext
		}
	}
	identity := map[string]any{"event_name": snakeEvent(event), "hooks": []any{handler}}
	if e.matcherSet && event != "Stop" && event != "UserPromptSubmit" && event != "Interrupt" {
		identity["matcher"] = e.Matcher
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(identity)
	sum := sha256.Sum256(bytes.TrimSuffix(b.Bytes(), []byte("\n")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// snakeEvent is Codex's spelling of an event in a trust key.
func snakeEvent(event string) string {
	var b strings.Builder
	for i, r := range event {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}
