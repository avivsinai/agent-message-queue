//go:build darwin || linux

package cli

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"golang.org/x/sys/unix"
)

func bindStartupSignalMarker(marker wakeDialogMarker, hold bool, binaryPath string, args []string) (wakeDialogMarker, error) {
	if !hold {
		return marker, nil
	}
	if marker.Launch == nil {
		holder, err := launch.HolderOf(os.Getpid())
		if err != nil {
			return marker, err
		}
		marker.Launch = &holder
	}
	provider := launch.ProviderForExecutable(binaryPath)
	if provider == launch.CodexProvider {
		marker.RolloutEvidence = codexSessionMetaEvidenceAvailable(binaryPath)
	}
	if provider != launch.ClaudeProvider && provider != launch.PiProvider {
		return marker, nil
	}
	if marker.PromptID == "" {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return marker, err
		}
		marker.PromptID = hex.EncodeToString(nonce[:])
	}
	if marker.SessionID == "" {
		marker.SessionID = startupProviderSessionID(args)
	}
	return marker, nil
}

func startupProviderSessionID(args []string) string {
	for i, arg := range args {
		if (arg == "--session-id" || arg == "--resume") && i+1 < len(args) {
			id := args[i+1]
			if strings.HasPrefix(id, "${") || strings.HasPrefix(id, "__AMQ_") {
				return ""
			}
			return id
		}
	}
	return ""
}

func bindStartupConversation(root, handle string, marker wakeDialogMarker, sessionID, signalNonce string) (wakeDialogMarker, error) {
	if sessionID == "" {
		return marker, nil
	}
	if marker.SessionID != "" && marker.SessionID != sessionID {
		return marker, fmt.Errorf("startup session changed")
	}
	marker.SessionID = sessionID
	marker.SignalNonce = signalNonce
	// The managed wrapper execs the provider, so this PID remains the
	// provider PID for hook ancestry and native process identity.
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		return marker, err
	}
	marker.Launch = &holder
	agentDir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		return marker, err
	}
	defer func() { _ = agentDir.Close() }()
	raw, err := json.Marshal(marker)
	if err != nil {
		return marker, err
	}
	err = agentDir.withFD(func(dirfd int) error {
		return replaceStartupDialogMarkerUnlessAt(dirfd, agentDir, append(raw, '\n'), func(current []byte) bool {
			var existing wakeDialogMarker
			return json.Unmarshal(current, &existing) != nil || existing.Event != wakeDialogStartupEvent || existing.OpenedAt != marker.OpenedAt
		})
	})
	if err != nil {
		return marker, err
	}
	current, held, err := currentStartupDialogMarker(root, handle)
	if err != nil || !held || current.OpenedAt != marker.OpenedAt || current.SessionID != sessionID {
		return marker, fmt.Errorf("startup session binding did not persist")
	}
	return current, nil
}

func startupSignalCloseArgs(root, handle string, marker wakeDialogMarker) []string {
	args := startupCloseArgs(root, handle, marker)
	args = append(args[:len(args)-1], "--startup-token", marker.PromptID)
	if marker.SessionID != "" {
		args = append(args, "--session-id", marker.SessionID)
	}
	return append(args, "close-startup")
}

func startupSignalShellCommand(executable, root, handle string, marker wakeDialogMarker) string {
	var command strings.Builder
	command.WriteString(shellQuote(executable))
	command.WriteString(" wake dialog")
	for _, arg := range startupSignalCloseArgs(root, handle, marker) {
		command.WriteByte(' ')
		command.WriteString(shellQuote(arg))
	}
	command.WriteString(" || true")
	return command.String()
}

func writeStartupSignalFiles(ticket launch.ExecutionTicket, root, handle string, marker wakeDialogMarker) ([]string, error) {
	var paths []string
	for _, dynamic := range ticket.DynamicArgv {
		if dynamic.Kind != launch.DynamicArgClaudeStartupSettings && dynamic.Kind != launch.DynamicArgPiStartupExtension {
			continue
		}
		var data []byte
		var err error
		path, pathErr := launch.StartupSignalPath(ticket, dynamic.Kind)
		if pathErr != nil {
			return nil, pathErr
		}
		switch dynamic.Kind {
		case launch.DynamicArgClaudeStartupSettings:
			hook := []any{map[string]any{"hooks": []any{map[string]any{
				"type": "command", "command": startupSignalShellCommand(ticket.AMQExecutable, root, handle, marker), "timeout": 5,
			}}}}
			data, err = json.Marshal(map[string]any{"hooks": map[string]any{
				"SessionStart": hook, "UserPromptSubmit": hook,
			}})
		case launch.DynamicArgPiStartupExtension:
			closeArgs := append([]string{"wake", "dialog"}, startupSignalCloseArgs(root, handle, marker)...)
			args, _ := json.Marshal(closeArgs)
			executable, _ := json.Marshal(ticket.AMQExecutable)
			data = []byte("import { spawn } from \"node:child_process\";\n" +
				"export default function(pi) {\n" +
				"  const closeStartup = () => {\n" +
				"    const child = spawn(" + string(executable) + ", " + string(args) + ", { stdio: \"ignore\" });\n" +
				"    child.on(\"error\", () => {});\n" +
				"  };\n" +
				"  pi.on(\"session_start\", (event) => {\n" +
				"    if ([\"startup\", \"new\", \"resume\"].includes(event?.reason)) closeStartup();\n" +
				"  });\n" +
				"  pi.on(\"turn_start\", closeStartup);\n" +
				"}\n")
		default:
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := writeLaunchPrivateFile(path, data); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func writeLaunchPrivateFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("startup signal directory is not owner-only: %s", dir)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("startup signal directory owner mismatch: %s", dir)
	}
	if existingInfo, err := os.Lstat(path); err == nil {
		if !existingInfo.Mode().IsRegular() || existingInfo.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("startup signal file is not owner-only: %s", filepath.Base(path))
		}
		if stat, ok := existingInfo.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
			return fmt.Errorf("startup signal file owner mismatch: %s", filepath.Base(path))
		}
		fd, openErr := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if openErr != nil {
			return openErr
		}
		file := os.NewFile(uintptr(fd), path)
		existing, readErr := io.ReadAll(file)
		closeErr := file.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		if !bytes.Equal(existing, data) {
			return fmt.Errorf("startup signal file changed: %s", filepath.Base(path))
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	fd, err := unix.Open(path, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.Remove(path)
		}
	}()
	file := os.NewFile(uintptr(fd), path)
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	dirFD, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	syncErr := unix.Fsync(dirFD)
	closeErr := unix.Close(dirFD)
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	complete = true
	return nil
}

func startupSignalNonce(marker wakeDialogMarker) string {
	if marker.SignalNonce != "" {
		return marker.SignalNonce
	}
	return marker.PromptID
}

func writeManualStartupSignal(root, handle, binaryPath string, marker wakeDialogMarker) (args, paths []string, err error) {
	provider := launch.ProviderForExecutable(binaryPath)
	var kind launch.DynamicArgKind
	flag := ""
	switch provider {
	case launch.ClaudeProvider:
		kind, flag = launch.DynamicArgClaudeStartupSettings, "--settings"
	case launch.PiProvider:
		kind, flag = launch.DynamicArgPiStartupExtension, "--extension"
	default:
		return nil, nil, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	ticket := launch.ExecutionTicket{
		Handle: handle, LaunchNonce: startupSignalNonce(marker), Provider: provider,
		AMQExecutable: executable, DynamicArgv: []launch.DynamicArg{{Kind: kind}},
	}
	paths, err = writeStartupSignalFiles(ticket, root, handle, marker)
	if err != nil {
		return nil, nil, err
	}
	path, err := launch.StartupSignalPath(ticket, kind)
	if err != nil {
		removeStartupSignalFiles(paths)
		return nil, nil, err
	}
	return []string{flag, path}, paths, nil
}

func dropStartupSignalSlots(ticket launch.ExecutionTicket) launch.ExecutionTicket {
	ticket.TargetArgv = append([]string(nil), ticket.TargetArgv...)
	ticket.DynamicArgv = append([]launch.DynamicArg(nil), ticket.DynamicArgv...)
	if ticket.InitialInput != nil {
		initial := *ticket.InitialInput
		ticket.InitialInput = &initial
	}
	for _, dynamic := range ticket.DynamicArgv {
		if dynamic.Kind != launch.DynamicArgClaudeStartupSettings && dynamic.Kind != launch.DynamicArgPiStartupExtension {
			continue
		}
		i := dynamic.Index
		if i < 2 || i >= len(ticket.TargetArgv) {
			return ticket
		}
		ticket.TargetArgv = append(ticket.TargetArgv[:i-1], ticket.TargetArgv[i+1:]...)
		if ticket.InitialInput != nil && ticket.InitialInput.ArgvIndex > i {
			ticket.InitialInput.ArgvIndex -= 2
		}
		adjusted := ticket.DynamicArgv[:0]
		for _, other := range ticket.DynamicArgv {
			if other.Index == i && other.Kind == dynamic.Kind {
				continue
			}
			if other.Index > i {
				other.Index -= 2
			}
			adjusted = append(adjusted, other)
		}
		ticket.DynamicArgv = adjusted
		return ticket
	}
	return ticket
}

func removeStartupSignalFiles(paths []string) {
	for _, path := range paths {
		_ = os.Remove(path)
	}
}

func removeStartupSignalFilesForMarker(handle string, marker wakeDialogMarker) error {
	if handle == "" || startupSignalNonce(marker) == "" {
		return nil
	}
	var kind launch.DynamicArgKind
	switch marker.Harness {
	case launch.ClaudeProvider:
		kind = launch.DynamicArgClaudeStartupSettings
	case launch.PiProvider:
		kind = launch.DynamicArgPiStartupExtension
	default:
		return nil
	}
	ticket := launch.ExecutionTicket{Handle: handle, LaunchNonce: startupSignalNonce(marker), Provider: marker.Harness,
		DynamicArgv: []launch.DynamicArg{{Kind: kind}}}
	return launch.RemoveStartupSignalFiles(ticket)
}
