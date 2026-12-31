//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

var errClaudeNativeRegistryMismatch = errors.New("native parent registry does not match the bound launch")

const (
	envClaudeNativeLaunch     = "AMQ_CLAUDE_NATIVE_LAUNCH"
	claudeNativeStartupKind   = "claude-native-startup"
	claudeNativeReadyName     = ".wake.claude-native-ready"
	claudeNativeStateName     = ".wake.claude-native"
	claudeNativeMetadataLimit = 64 << 10
)

type claudeNativeLaunch struct {
	SessionID string                `json:"session_id"`
	Cwd       string                `json:"cwd"`
	Home      string                `json:"home"`
	Launch    launch.HolderIdentity `json:"launch"`
}

type claudeNativeReady struct {
	Schema    int                   `json:"schema"`
	SessionID string                `json:"session_id"`
	Launch    launch.HolderIdentity `json:"launch"`
}

// claudeNativeRegistry is the part of Claude Code's per-process session
// record (sessions/<pid>.json in its config dir) that AMQ reads.
type claudeNativeRegistry struct {
	PID       int    `json:"pid"`
	SessionID string `json:"sessionId"`
	// HostSessionID is the id of the chat when an application hosts Claude
	// Code and this session is the chat itself.
	HostSessionID string `json:"hostSessionId"`
	Name          string `json:"name"`
	NameSource    string `json:"nameSource"`
	Cwd           string `json:"cwd"`
	Version       string `json:"version"`
	Status        string `json:"status"`
	ProcStart     string `json:"procStart"`
	Protocol      int    `json:"peerProtocol"`
	Kind          string `json:"kind"`
	Entrypoint    string `json:"entrypoint"`
	PidDomain     string `json:"pidDomain"`
	Socket        string `json:"messagingSocketPath"`
}

// readClaudeSessionRecord reads the session record Claude Code process pid
// keeps under config dir dir. The record must name pid.
func readClaudeSessionRecord(dir string, pid int) (claudeNativeRegistry, error) {
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json"), claudeNativeMetadataLimit)
	if err != nil {
		return claudeNativeRegistry{}, err
	}
	var reg claudeNativeRegistry
	if err := json.Unmarshal(raw, &reg); err != nil {
		return reg, err
	}
	if reg.PID != pid {
		return reg, errClaudeNativeRegistryMismatch
	}
	return reg, nil
}

func prepareClaudeNativeLaunch(ticket *launch.ExecutionTicket) (*claudeNativeLaunch, error) {
	if runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("claude-native requires macOS")
	}
	if !ticket.IsFreshClaudeLaunch() || !launch.ClaudeNativeVersionSupported(ticket.ProviderVersion) {
		return nil, fmt.Errorf("claude-native requires a fresh managed Claude %s or later launch without a wrapper", launch.ClaudeNativeMinimumVersion)
	}
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir != "" && !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("claude-native needs an absolute CLAUDE_CONFIG_DIR (it is %q)", dir)
	}
	home, err := harness.UserClaudeConfigDir()
	if err != nil {
		return nil, err
	}
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		return nil, err
	}
	return &claudeNativeLaunch{SessionID: ticket.ConversationID, Cwd: ticket.Cwd, Home: home, Launch: holder}, nil
}

func readClaudeNativeLaunch() (*claudeNativeLaunch, error) {
	if runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("claude-native requires macOS")
	}
	raw := os.Getenv(envClaudeNativeLaunch)
	if raw == "" || len(raw) > 4096 {
		return nil, fmt.Errorf("claude-native requires its private managed launch binding")
	}
	var binding claudeNativeLaunch
	if err := json.Unmarshal([]byte(raw), &binding); err != nil {
		return nil, fmt.Errorf("invalid native launch binding: %w", err)
	}
	if binding.SessionID == "" || !filepath.IsAbs(binding.Cwd) || !filepath.IsAbs(binding.Home) || binding.Launch.PID <= 0 || binding.Launch.ProcessStart == "" {
		return nil, fmt.Errorf("incomplete native launch binding")
	}
	return &binding, nil
}

func readClaudeNativeRegistry(binding claudeNativeLaunch) (claudeNativeRegistry, error) {
	reg, err := readClaudeSessionRecord(binding.Home, binding.Launch.PID)
	if err != nil {
		return reg, err
	}
	if reg.SessionID != binding.SessionID || reg.Cwd != binding.Cwd {
		return reg, errClaudeNativeRegistryMismatch
	}
	if reg.Protocol != 1 {
		return reg, fmt.Errorf("this Claude Code session states peer protocol %d; claude-native speaks protocol 1: %w", reg.Protocol, errClaudeNativeRegistryMismatch)
	}
	if reg.Kind != "interactive" || !filepath.IsAbs(reg.Socket) {
		return reg, errClaudeNativeRegistryMismatch
	}
	return reg, nil
}

// acknowledgeClaudeNativeStartup accepts only the launched session's own
// startup/prompt hook. Trust records and marker absence do not create a ready signal.
func acknowledgeClaudeNativeStartup(dirfd int, dir *wakeAgentDir, marker wakeDialogMarker, input wakeDialogHookInput) bool {
	if marker.Launch == nil || marker.SessionID == "" || input.emptyInput || !input.ownIdentity ||
		input.SessionID != marker.SessionID || (input.Event != "SessionStart" && input.Event != "UserPromptSubmit") ||
		!launch.RunsUnderProcess(*marker.Launch) {
		return false
	}
	home, err := harness.UserClaudeConfigDir()
	if err != nil {
		return false
	}
	binding := claudeNativeLaunch{SessionID: marker.SessionID, Cwd: marker.Cwd, Home: home, Launch: *marker.Launch}
	if _, err := readClaudeNativeRegistry(binding); err != nil {
		return false
	}
	raw, err := json.Marshal(claudeNativeReady{Schema: 1, SessionID: marker.SessionID, Launch: *marker.Launch})
	if err != nil {
		return false
	}
	return writeWakeRepairMetadataAt(dirfd, dir, claudeNativeReadyName, "native startup acknowledgement", append(raw, '\n'), claudeNativeMetadataLimit) == nil
}

// acknowledgeClaudeNativeOperatorClose turns the operator's exact Startup
// close into the native ready proof for the same session and launch.
func acknowledgeClaudeNativeOperatorClose(dirfd int, dir *wakeAgentDir, marker wakeDialogMarker) bool {
	if marker.Launch == nil || marker.SessionID == "" {
		return false
	}
	raw, err := json.Marshal(claudeNativeReady{Schema: 1, SessionID: marker.SessionID, Launch: *marker.Launch})
	if err != nil {
		return false
	}
	return writeWakeRepairMetadataAt(dirfd, dir, claudeNativeReadyName, "native startup acknowledgement", append(raw, '\n'), claudeNativeMetadataLimit) == nil
}

// The launch binding allows the positive hook acknowledgement to survive
// another installed close handler removing the startup marker first.
func acknowledgeClaudeNativeHook(dirfd int, dir *wakeAgentDir, input wakeDialogHookInput) {
	binding, err := readClaudeNativeLaunch()
	if err != nil {
		return
	}
	marker := wakeDialogMarker{SessionID: binding.SessionID, Cwd: binding.Cwd, Launch: &binding.Launch}
	_ = acknowledgeClaudeNativeStartup(dirfd, dir, marker, input)
}

func decodeClaudeNativeMetadata(raw []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("native metadata has trailing content")
	}
	return nil
}

// claudeNativeReadyCloses reports whether the ready file (the native
// startup acknowledgement acknowledgeClaudeNativeStartup wrote for this
// session and launch) matches session and launch. One proof, two callers:
// the wake's notifier (claudeNativeNotifier.ready) treats a non-matching
// ready file as unavailable and keeps its hold; doctor reads a match as the
// marker's close, read-only. A file that cannot be read or decoded proves
// nothing.
func claudeNativeReadyCloses(dir *wakeAgentDir, session string, launchHolder launch.HolderIdentity) bool {
	var proof bool
	_ = dir.withFD(func(fd int) error {
		data, _, exists, err := readWakeRepairMetadataAt(fd, claudeNativeReadyName, "native startup acknowledgement", filepath.Join(dir.path, claudeNativeReadyName), claudeNativeMetadataLimit)
		if err != nil || !exists {
			return nil
		}
		var ready claudeNativeReady
		if decodeClaudeNativeMetadata(data, &ready) != nil {
			return nil
		}
		proof = ready.Schema == 1 && ready.SessionID == session && ready.Launch == launchHolder
		return nil
	})
	return proof
}
