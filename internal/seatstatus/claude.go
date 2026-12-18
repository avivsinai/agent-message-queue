package seatstatus

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/semver"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

const ClaudeHookMarker = "AMQ_SEAT_STATUS_HOOK=1 "

var ClaudeHookEvents = []string{"SessionStart", "UserPromptSubmit", "Stop", "Notification", "StopFailure"}

type ClaudeVersion [3]int

var ClaudeOptionalEventFloor = ClaudeVersion{2, 1, 78}

func (v ClaudeVersion) atLeast(floor ClaudeVersion) bool {
	for i := range v {
		if v[i] != floor[i] {
			return v[i] > floor[i]
		}
	}
	return true
}

// ClaudeHooks returns the status chain shared by user settings and managed
// inline settings. AM_ME admits a managed seat; the binding files preserve
// joined sessions. Both installation paths use this exact command string.
func ClaudeHooks(bin string, version ClaudeVersion, versionKnown bool) []hookfile.CommandHook {
	bound := func(env string) string {
		return `[ -e "${HOME-}/.amq/claude-sessions/sessions/${` + env + `-}.json" ]`
	}
	identityGate := `[ -n "${AM_ME-}" ] || ` + bound(sessionguard.ClaudeSessionEnv) + ` || ` + bound(sessionguard.ClaudeHostSessionEnv) + ` || exit 0; `
	gate := ClaudeHookMarker + `[ "${AMQ_SEAT_STATUS-1}" != 0 ] || exit 0; ` + identityGate
	command := gate + hookfile.GuardAbsentBinary(bin, "", "--no-update-check coop hook seat-status --host-pid \"$PPID\"") + " >/dev/null || true"
	owns := func(command string) bool { return strings.HasPrefix(command, ClaudeHookMarker) }
	hook := func(event, matcher string) hookfile.CommandHook {
		return hookfile.CommandHook{Event: event, Matcher: matcher, Marker: ClaudeHookMarker, Command: command, Timeout: 2, Owns: owns}
	}
	hooks := []hookfile.CommandHook{
		hook("SessionStart", "startup|resume|clear"),
		hook("UserPromptSubmit", ""),
		hook("Stop", ""),
	}
	// Claude 2.1.101 and earlier can ignore the whole settings file on an
	// unknown event. Optional events therefore require an admitted version.
	if versionKnown && version.atLeast(ClaudeOptionalEventFloor) {
		hooks = append(hooks, hook("Notification", "idle_prompt"), hook("StopFailure", ""))
	}
	return hooks
}

func parseClaudeVersion(release string) (ClaudeVersion, bool) {
	parsed, known := semver.Parse(release)
	if !known {
		return ClaudeVersion{}, false
	}
	var version ClaudeVersion
	for i := range version {
		value, err := strconv.Atoi(parsed.Core[i])
		if err != nil {
			return ClaudeVersion{}, false
		}
		version[i] = value
	}
	return version, true
}

// ClaudeOptionalEventsSupported reports whether a live release can parse the
// optional Notification and StopFailure events.
func ClaudeOptionalEventsSupported(release string) bool {
	version, known := parseClaudeVersion(release)
	return known && version.atLeast(ClaudeOptionalEventFloor)
}

// ClaudeSettingsJSONForRelease renders settings from the admitted provider
// release. Unknown or malformed releases keep only the three base events.
func ClaudeSettingsJSONForRelease(bin, release string) (string, error) {
	version, known := parseClaudeVersion(release)
	return ClaudeSettingsJSON(bin, version, known)
}

// ValidateClaudeSettingsJSON accepts only the exact settings document AMQ
// generates. Saved execution plans use this to separate generated hooks from
// user declarations without admitting arbitrary inline hooks.
func ValidateClaudeSettingsJSON(raw string) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &top); err != nil {
		return err
	}
	if len(top) != 1 || top["hooks"] == nil {
		return fmt.Errorf("settings must contain only hooks")
	}
	var doc struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return err
	}
	executable := ""
	for _, groups := range doc.Hooks {
		for _, group := range groups {
			for _, hook := range group.Hooks {
				guarded, err := claudeSettingsExecutable(hook.Command)
				if err != nil {
					return err
				}
				executable = guarded
			}
		}
	}
	if executable == "" {
		return fmt.Errorf("missing guarded AMQ executable")
	}
	expected, err := ClaudeSettingsJSON(executable, ClaudeOptionalEventFloor, true)
	if err != nil {
		return err
	}
	if raw != expected {
		// Older plans may contain only the base events admitted before the
		// optional-event version floor.
		base, baseErr := ClaudeSettingsJSON(executable, ClaudeVersion{}, false)
		if baseErr != nil || raw != base {
			return fmt.Errorf("settings are not AMQ seat-status hooks")
		}
	}
	return nil
}

func claudeSettingsExecutable(command string) (string, error) {
	const guard = "[ ! -e "
	start := strings.Index(command, guard)
	if start < 0 {
		return "", fmt.Errorf("missing guarded AMQ executable")
	}
	guarded, rest, ok := claudeShellQuotedPrefix(command[start+len(guard):])
	if !ok || !strings.HasPrefix(rest, " ] || ") {
		return "", fmt.Errorf("invalid AMQ executable guard")
	}
	invoked, _, ok := claudeShellQuotedPrefix(rest[len(" ] || "):])
	if !ok || guarded == "" || guarded != invoked || !filepath.IsAbs(guarded) {
		return "", fmt.Errorf("invalid guarded AMQ executable")
	}
	return guarded, nil
}

// claudeShellQuotedPrefix decodes exactly hookfile.ShellQuote's single-quote
// form. It is not a general shell parser.
func claudeShellQuotedPrefix(value string) (decoded, rest string, ok bool) {
	if !strings.HasPrefix(value, "'") {
		return "", value, false
	}
	for i := 1; i < len(value); {
		if value[i] != '\'' {
			decoded += string(value[i])
			i++
			continue
		}
		if strings.HasPrefix(value[i:], `'\''`) {
			decoded += "'"
			i += len(`'\''`)
			continue
		}
		return decoded, value[i+1:], true
	}
	return "", value, false
}

// ClaudeSettingsJSON renders only Claude's top-level hooks key. The inline
// JSON contains no permission, model, or other user-setting override.
func ClaudeSettingsJSON(bin string, version ClaudeVersion, versionKnown bool) (string, error) {
	groups := map[string][]json.RawMessage{}
	for _, hook := range ClaudeHooks(bin, version, versionKnown) {
		groups[hook.Event] = append(groups[hook.Event], json.RawMessage(hookfile.CommandEntry(hook)))
	}
	raw, err := json.Marshal(struct {
		Hooks map[string][]json.RawMessage `json:"hooks"`
	}{Hooks: groups})
	return string(raw), err
}
