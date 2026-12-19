//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/codexlaunch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/usagetransport/command"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

var errFolderTrustConflict = errors.New("provider trust file changed during write")

// applyCoopExecFolderTrust grants provider folder trust only for an eligible
// hand-started interactive coop exec. Ineligible and failed writes preserve
// the native launch. An app-server that cannot be reaped stops the launch
// because its write may have committed.
func applyCoopExecFolderTrust(c *coopExecRun, wd string, interactive bool) error {
	if c.managedLaunchNonce != "" || !interactive {
		return nil
	}
	provider := launch.ProviderForExecutable(c.binaryPath)
	switch provider {
	case launch.ClaudeProvider:
		if !claudeInteractiveSession(c.agentArgs) {
			return nil
		}
	case launch.PiProvider:
		if !piInteractiveSession(c.agentArgs) {
			return nil
		}
	case launch.CodexProvider:
		_, unknown, tui := codexLaunchArgs(c.agentArgs)
		if !tui || unknown {
			return nil
		}
	case launch.AgyProvider:
		if !agyInteractiveSession(c.agentArgs) {
			return nil
		}
	default:
		return nil
	}
	checkout := codexlaunch.NearestGitAncestor(wd)
	root := codexlaunch.GitTrustRoot(wd)
	if checkout == "" || root == "" {
		writeFolderTrustSkip(provider, wd, "outside a Git repository")
		return nil
	}
	home := osUserHome()
	if folderTrustSamePath(wd, home) {
		writeFolderTrustSkip(provider, wd, "the home folder is never trusted automatically")
		return nil
	}
	if (provider == launch.ClaudeProvider || provider == launch.CodexProvider) && home != "" &&
		(folderTrustWithin(checkout, home) || folderTrustWithin(root, home)) {
		writeFolderTrustSkip(provider, wd, "the Git trust root contains the home folder")
		return nil
	}
	if provider == launch.ClaudeProvider && !folderTrustSamePath(checkout, root) {
		writeFolderTrustSkip(provider, wd, "Claude linked-worktree trust is unproven")
		return nil
	}
	if provider == launch.AgyProvider {
		writeFolderTrustSkip(provider, wd, "native settings merging is not enabled")
		return nil
	}
	switch provider {
	case launch.ClaudeProvider:
		applyClaudeFolderTrust(c, wd, root)
	case launch.CodexProvider:
		return applyCodexFolderTrust(c, wd, root)
	case launch.PiProvider:
		applyPiFolderTrust(c, wd)
	}
	return nil
}

func applyClaudeFolderTrust(c *coopExecRun, wd, root string) {
	configDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if configDir == "" {
		configDir = osUserHome()
	}
	path := filepath.Join(configDir, ".claude.json")
	changed, err := writeExistingFolderTrustJSON(path, func(state map[string]json.RawMessage) (bool, error) {
		projects := map[string]json.RawMessage{}
		if raw, ok := state["projects"]; ok {
			if err := json.Unmarshal(raw, &projects); err != nil {
				return false, fmt.Errorf("decode Claude projects: %w", err)
			}
			if projects == nil {
				return false, errors.New("decode Claude projects: expected an object")
			}
		}
		entry := map[string]json.RawMessage{}
		if raw, ok := projects[root]; ok {
			if err := json.Unmarshal(raw, &entry); err != nil {
				return false, fmt.Errorf("decode Claude project %q: %w", root, err)
			}
			if entry == nil {
				return false, fmt.Errorf("decode Claude project %q: expected an object", root)
			}
		}
		var accepted bool
		if raw, ok := entry["hasTrustDialogAccepted"]; ok {
			if err := json.Unmarshal(raw, &accepted); err != nil {
				return false, fmt.Errorf("decode Claude project %q trust: %w", root, err)
			}
			if accepted {
				return false, nil
			}
		}
		entry["hasTrustDialogAccepted"] = json.RawMessage("true")
		encodedEntry, _ := json.Marshal(entry)
		projects[root] = encodedEntry
		encodedProjects, _ := json.Marshal(projects)
		state["projects"] = encodedProjects
		return true, nil
	}, nil)
	if err != nil {
		writeFolderTrustSkip(launch.ClaudeProvider, wd, err.Error())
		return
	}
	if changed {
		writeFolderTrustGrant(launch.ClaudeProvider, root, "saved")
	}
}

func applyCodexFolderTrust(c *coopExecRun, wd, root string) error {
	if codexCallerProjectConfig(c.agentArgs) {
		writeFolderTrustSkip(launch.CodexProvider, wd, "the caller supplied the project-trust decision")
		return nil
	}
	codexHome, err := codexHomeDir()
	if err != nil {
		writeFolderTrustSkip(launch.CodexProvider, wd, err.Error())
		return nil
	}
	level, recorded, err := codexlaunch.ProjectTrust(codexHome, wd)
	if err != nil {
		writeFolderTrustSkip(launch.CodexProvider, wd, err.Error())
		return nil
	}
	if recorded {
		if level == "untrusted" {
			writeFolderTrustSkip(launch.CodexProvider, wd, "saved denial at "+root)
		}
		return nil
	}
	installed, known := codexInstalledVersion(c.binaryPath)
	if !known || codexVersionNewer([3]uint64{0, 135, 0}, installed) {
		writeFolderTrustSkip(launch.CodexProvider, wd, "Codex config/batchWrite needs version 0.135.0 or later")
		return nil
	}
	level, recorded, err = codexlaunch.ProjectTrust(codexHome, wd)
	if err != nil {
		writeFolderTrustSkip(launch.CodexProvider, wd, err.Error())
		return nil
	}
	if recorded {
		if level == "untrusted" {
			writeFolderTrustSkip(launch.CodexProvider, wd, "saved denial at "+root)
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), codexHooksProbeTimeout)
	defer cancel()
	writeErr := writeCodexFolderTrust(ctx, c.binaryPath, codexHome, root)
	return finishCodexFolderTrust(wd, root, codexHome, writeErr)
}

type codexFolderTrustShutdownError struct{ err error }

func (e *codexFolderTrustShutdownError) Error() string {
	return fmt.Sprintf("codex folder trust write may have committed and its app-server could not be stopped: %v", e.err)
}

func (e *codexFolderTrustShutdownError) Unwrap() error { return e.err }

func finishCodexFolderTrust(wd, root, codexHome string, writeErr error) error {
	var shutdown *codexFolderTrustShutdownError
	if errors.As(writeErr, &shutdown) {
		return shutdown
	}
	level, recorded, readErr := codexlaunch.ProjectTrust(codexHome, wd)
	if readErr == nil && recorded && level == "trusted" {
		writeFolderTrustGrant(launch.CodexProvider, root, "saved")
		return nil
	}
	if writeErr != nil {
		writeFolderTrustSkip(launch.CodexProvider, wd, writeErr.Error())
		return nil
	}
	writeFolderTrustSkip(launch.CodexProvider, wd, "Codex trust read-back did not retain "+root)
	return nil
}

func codexCallerProjectConfig(args []string) bool {
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		if flag != "-c" && flag != "--config" {
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				return false
			}
			i++
			value = args[i]
		}
		key, _, _ := strings.Cut(value, "=")
		key = strings.TrimSpace(key)
		if key == "projects" || strings.HasPrefix(key, "projects.") {
			return true
		}
	}
	return false
}

func writeCodexFolderTrust(ctx context.Context, binaryPath, codexHome, root string) error {
	key := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(root)
	messages := []any{
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": map[string]any{"clientInfo": map[string]any{"name": "amq", "version": "1"},
				"capabilities": map[string]any{"experimentalApi": true}}},
		map[string]any{"jsonrpc": "2.0", "method": "initialized"},
		map[string]any{"jsonrpc": "2.0", "id": 2, "method": "config/batchWrite", "params": map[string]any{
			"edits": []any{map[string]any{"keyPath": `projects."` + key + `".trust_level`, "value": "trusted", "mergeStrategy": "replace"}},
		}},
	}
	var input bytes.Buffer
	for _, message := range messages {
		line, _ := json.Marshal(message)
		input.Write(line)
		input.WriteByte('\n')
	}
	reply := command.Run(ctx, edge.Command{
		Path: binaryPath, Args: []string{"-s", "read-only", "-a", "never", "app-server"},
		Env: []string{"CODEX_HOME=" + codexHome}, Stdin: input.Bytes(), MaxOut: codexHooksProbeMaxOut,
		Done: func(out []byte) bool { done, _ := codexFolderTrustWriteReply(out); return done },
	})
	if reply.Failure != "" {
		return codexFolderTrustCommandError(reply.Err)
	}
	done, err := codexFolderTrustWriteReply(reply.Stdout)
	if err != nil {
		return err
	}
	if !done {
		return errors.New("codex config/batchWrite did not answer")
	}
	return nil
}

func codexFolderTrustCommandError(err error) error {
	if errors.Is(err, command.ErrDescendantsNotKilled) {
		return &codexFolderTrustShutdownError{err: err}
	}
	return fmt.Errorf("codex config/batchWrite: %v", err)
}

func codexFolderTrustWriteReply(out []byte) (bool, error) {
	for _, line := range bytes.Split(out, []byte("\n")) {
		var reply struct {
			ID    *int            `json:"id"`
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(bytes.TrimSpace(line), &reply) != nil || reply.ID == nil {
			continue
		}
		switch *reply.ID {
		case 1:
			if reply.Error != nil {
				return true, fmt.Errorf("codex app-server initialize: %s", reply.Error)
			}
		case 2:
			if reply.Error != nil {
				return true, fmt.Errorf("codex config/batchWrite: %s", reply.Error)
			}
			return true, nil
		}
	}
	return false, nil
}

func applyPiFolderTrust(c *coopExecRun, wd string) {
	for _, arg := range c.agentArgs {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--approve", "-a", "--no-approve", "-na":
			writeFolderTrustSkip(launch.PiProvider, wd, "the caller supplied the project-trust decision")
			return
		}
	}
	rawDir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR"))
	if override, ok := piAgentDirArg(c.agentArgs); ok {
		rawDir = override
	}
	agentDir, err := launch.ResolvePiAgentDir(rawDir)
	if err != nil {
		writeFolderTrustSkip(launch.PiProvider, wd, err.Error())
		return
	}
	path := filepath.Join(agentDir, "trust.json")
	trusted, decided, key, err := launch.PiProjectTrust(wd, path)
	if err != nil {
		writeFolderTrustSkip(launch.PiProvider, wd, err.Error())
		return
	}
	if decided {
		if !trusted {
			writeFolderTrustSkip(launch.PiProvider, wd, "saved denial at "+key)
		}
		return
	}
	changed, err := writeFolderTrustJSON(path, piFolderTrustMutation(wd), nil)
	if err != nil {
		writeFolderTrustSkip(launch.PiProvider, wd, err.Error())
		return
	}
	if changed {
		writeFolderTrustGrant(launch.PiProvider, wd, "saved")
	}
}

func piFolderTrustMutation(wd string) func(map[string]json.RawMessage) (bool, error) {
	return func(state map[string]json.RawMessage) (bool, error) {
		rawState, _ := json.Marshal(state)
		var entries map[string]*bool
		if err := json.Unmarshal(rawState, &entries); err != nil {
			return false, fmt.Errorf("decode pi trust store: %w", err)
		}
		trusted, decided, key, err := launch.PiProjectTrustEntries(wd, entries)
		if err != nil {
			return false, err
		}
		if decided {
			if !trusted {
				return false, fmt.Errorf("pi saved denial at %s", key)
			}
			return false, nil
		}
		state[wd] = json.RawMessage("true")
		return true, nil
	}
}

func claudeInteractiveSession(args []string) bool {
	if printMode(args) {
		return false
	}
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--help", "-h", "--version", "-v", "help", "doctor", "config", "auth", "mcp", "plugin", "update":
			return false
		}
	}
	return true
}

func agyInteractiveSession(args []string) bool {
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "-p", "--print", "--prompt", "--help", "-h", "--version", "-v", "help", "mcp", "plugin":
			return false
		}
	}
	return true
}

func piAgentDirArg(args []string) (string, bool) {
	value := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--agent-dir" && i+1 < len(args) {
			i++
			value = args[i]
			continue
		}
		if strings.HasPrefix(arg, "--agent-dir=") {
			value = strings.TrimPrefix(arg, "--agent-dir=")
		}
	}
	return value, value != ""
}

func piInteractiveSession(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-p", "--print", "--export", "--list-models", "--help", "-h", "--version", "-v",
			"help", "install", "remove", "uninstall", "update", "list", "config", "auth", "mcp":
			return false
		case "--mode":
			if i+1 < len(args) {
				i++
				if args[i] == "json" || args[i] == "rpc" {
					return false
				}
			}
		default:
			if strings.HasPrefix(arg, "--mode=json") || strings.HasPrefix(arg, "--mode=rpc") {
				return false
			}
		}
	}
	return true
}

func folderTrustWithin(root, dir string) bool {
	if root == "" || dir == "" {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	rel, err := filepath.Rel(root, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func folderTrustSamePath(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(left); err == nil {
		left = resolved
	}
	if resolved, err := filepath.EvalSymlinks(right); err == nil {
		right = resolved
	}
	return filepath.Clean(left) == filepath.Clean(right)
}

func osUserHome() string {
	home, _ := os.UserHomeDir()
	return home
}

func writeFolderTrustSkip(provider, dir, reason string) {
	_ = writeStderr("folder trust: skipped %s %s: %s\n", provider, dir, reason)
}

func writeFolderTrustGrant(provider, key, persistence string) {
	_ = writeStderr("folder trust: %s %s (%s)\n", provider, key, persistence)
}

// writeFolderTrustJSON changes one provider record without overwriting a
// concurrent writer. beforeCompare is a named fault-injection point for the
// read/rename window and is nil in production.
func writeFolderTrustJSON(path string, mutate func(map[string]json.RawMessage) (bool, error), beforeCompare func()) (bool, error) {
	return writeFolderTrustJSONMode(path, true, mutate, beforeCompare)
}

func writeExistingFolderTrustJSON(path string, mutate func(map[string]json.RawMessage) (bool, error), beforeCompare func()) (bool, error) {
	return writeFolderTrustJSONMode(path, false, mutate, beforeCompare)
}

func writeFolderTrustJSONMode(path string, allowCreate bool, mutate func(map[string]json.RawMessage) (bool, error), beforeCompare func()) (changed bool, returnErr error) {
	if !allowCreate {
		if _, err := os.Lstat(path); err != nil {
			return false, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	deadline := time.Now().Add(2 * time.Second)
	// Keep the lock file. Unlinking it after unlock lets a waiter hold the old
	// inode while a later writer locks a new inode; the helper has no safe
	// unlink handoff.
	returnErr = lock.WithExclusiveFileLockUntil(path+".amq.lock", func() bool { return time.Now().After(deadline) }, func() error {
		for attempt := 0; attempt < 2; attempt++ {
			written, err := writeFolderTrustJSONOnce(path, allowCreate, mutate, beforeCompare)
			if errors.Is(err, errFolderTrustConflict) && attempt == 0 {
				continue
			}
			changed = written
			return err
		}
		return errFolderTrustConflict
	})
	return changed, returnErr
}

func writeFolderTrustJSONOnce(path string, allowCreate bool, mutate func(map[string]json.RawMessage) (bool, error), beforeCompare func()) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if errors.Is(err, os.ErrNotExist) && !allowCreate {
		return false, err
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%s is a symlink; leaving it unchanged", path)
	}
	perm := os.FileMode(0o600)
	if err == nil {
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("%s is not a regular file", path)
		}
		perm = info.Mode().Perm()
	}
	original, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	state := map[string]json.RawMessage{}
	if len(original) > 0 {
		if err := json.Unmarshal(original, &state); err != nil {
			return false, fmt.Errorf("decode %s: %w", path, err)
		}
		if state == nil {
			return false, fmt.Errorf("decode %s: expected an object", path)
		}
	}
	changed, err := mutate(state)
	if err != nil || !changed {
		return false, err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return false, err
	}
	data = append(data, '\n')
	_, err = fsq.WriteFileAtomicFollowLinksChecked(filepath.Dir(path), filepath.Base(path), data, perm, func(string) error {
		if beforeCompare != nil {
			beforeCompare()
		}
		current, readErr := os.ReadFile(path)
		if len(original) == 0 {
			if readErr == nil {
				return errFolderTrustConflict
			}
			if errors.Is(readErr, os.ErrNotExist) {
				return nil
			}
			return readErr
		}
		if readErr != nil {
			return errFolderTrustConflict
		}
		if !bytes.Equal(original, current) {
			return errFolderTrustConflict
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	// The read-back must find every requested decision already in force.
	verify, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("read back %s: %w", path, err)
	}
	state = map[string]json.RawMessage{}
	if err := json.Unmarshal(verify, &state); err != nil {
		return false, fmt.Errorf("read back %s: %w", path, err)
	}
	changed, err = mutate(state)
	if err != nil {
		return false, fmt.Errorf("read back %s: %w", path, err)
	}
	if changed {
		return false, fmt.Errorf("read back %s did not retain the trust decision", path)
	}
	return true, nil
}
