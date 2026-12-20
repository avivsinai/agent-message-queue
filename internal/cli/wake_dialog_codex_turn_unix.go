//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/codexidentity"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	codexrollout "github.com/avivsinai/agent-message-queue/internal/remote/codex"
)

const (
	codexTurnReadLimit    = 4 << 20
	codexTurnPendingLimit = 2 << 20
	codexTurnCacheLimit   = 64
)

type codexTurnCacheKey struct {
	openedAt, sessionID, processStart string
	launchPID                         int
}

type codexTurnScan struct {
	mu       sync.Mutex
	path     string
	identity codexFileIdentity
	offset   int64
	pending  []byte
	first    bool
	skipLine bool
	invalid  bool
	final    bool
}

var codexTurnScans = struct {
	sync.Mutex
	entries map[codexTurnCacheKey]*codexTurnScan
	order   []codexTurnCacheKey
}{entries: make(map[codexTurnCacheKey]*codexTurnScan)}

func codexTurnScanForMarker(marker wakeDialogMarker) *codexTurnScan {
	key := codexTurnCacheKey{openedAt: marker.OpenedAt, sessionID: marker.SessionID}
	if marker.Launch != nil {
		key.launchPID, key.processStart = marker.Launch.PID, marker.Launch.ProcessStart
	}
	codexTurnScans.Lock()
	defer codexTurnScans.Unlock()
	if state := codexTurnScans.entries[key]; state != nil {
		return state
	}
	if len(codexTurnScans.order) >= codexTurnCacheLimit {
		oldest := codexTurnScans.order[0]
		codexTurnScans.order = codexTurnScans.order[1:]
		delete(codexTurnScans.entries, oldest)
	}
	state := &codexTurnScan{first: true}
	codexTurnScans.entries[key] = state
	codexTurnScans.order = append(codexTurnScans.order, key)
	return state
}

// codexEmbeddedStartupReady reports launch-owned session metadata or a later
// root turn for an embedded Codex process. A daemon thread has no such
// launch-owned descriptor and never creates this marker.
func codexEmbeddedStartupReady(marker wakeDialogMarker) bool {
	if marker.Harness != launch.CodexProvider || !marker.RolloutEvidence || marker.Launch == nil || marker.OpenedAt == "" ||
		(marker.SessionID == "" && marker.Kind == wakeStartupKindResumeDir) {
		return false
	}
	openedAt, err := time.Parse(time.RFC3339Nano, marker.OpenedAt)
	if err != nil {
		return false
	}
	holder, err := launch.HolderOf(marker.Launch.PID)
	if err != nil || holder != *marker.Launch {
		return false
	}
	state := codexTurnScanForMarker(marker)
	state.mu.Lock()
	path, identity := state.path, state.identity
	final, invalid := state.final, state.invalid
	state.mu.Unlock()
	if final {
		return true
	}
	if invalid {
		return false
	}
	if path == "" {
		path, identity, err = codexEmbeddedRollout(marker)
		if err != nil || path == "" {
			return false
		}
		state.mu.Lock()
		state.path, state.identity = path, identity
		state.mu.Unlock()
	}
	return scanCodexTurn(state, path, identity, marker.SessionID, openedAt)
}

func codexEmbeddedRollout(marker wakeDialogMarker) (string, codexFileIdentity, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	parents, err := codexProcessParents(ctx)
	if err != nil {
		return "", codexFileIdentity{}, err
	}
	providerPIDs := codexDescendantPIDs(marker.Launch.PID, parents)
	path, identity, err := codexExactOpenRollout(ctx, providerPIDs, marker.SessionID)
	if err != nil || path == "" {
		return "", codexFileIdentity{}, err
	}
	owned := make(map[int]bool, len(providerPIDs))
	for _, pid := range providerPIDs {
		owned[pid] = true
	}
	// Once the exact rollout exists, a second process holding it makes the
	// turn ambiguous. macOS checks all holders with one path-scoped call.
	if runtime.GOOS == "darwin" {
		other, err := codexDarwinOtherRolloutHolder(ctx, path, owned)
		if err != nil {
			return "", codexFileIdentity{}, err
		}
		if other {
			return "", codexFileIdentity{}, errCodexThreadNotReady
		}
		return path, identity, nil
	}
	for pid := range parents {
		if owned[pid] {
			continue
		}
		info := inspectCodexNamingProcess(pid)
		name := info.ExecutablePath
		if name == "" {
			name = info.Executable
		}
		name = strings.ToLower(filepath.Base(name))
		if name != "codex" && name != "node" && name != "nodejs" {
			continue
		}
		rollouts, err := codexOpenRolloutsForPID(ctx, pid)
		if err != nil {
			return "", codexFileIdentity{}, err
		}
		for _, rollout := range rollouts {
			if rollout.Path == path || rollout.Identity == identity {
				return "", codexFileIdentity{}, errCodexThreadNotReady
			}
		}
	}
	return path, identity, nil
}

func codexDarwinOtherRolloutHolder(ctx context.Context, path string, owned map[int]bool) (bool, error) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	} else {
		path = filepath.Clean(path)
	}
	cmd := exec.CommandContext(ctx, "lsof", "-a", "-Fn", "--", path)
	output := harness.BoundedOutput{Limit: codexNamedMaxToolOutput}
	cmd.Stdout, cmd.Stderr = &output, &output
	runErr := cmd.Run()
	selfPID := 0
	if cmd.Process != nil {
		selfPID = cmd.Process.Pid
	}
	currentPID := 0
	for _, line := range strings.Split(output.String(), "\n") {
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			currentPID, _ = strconv.Atoi(line[1:])
		case 'n':
			if filepath.Clean(line[1:]) == filepath.Clean(path) && currentPID != selfPID && !owned[currentPID] {
				return true, nil
			}
		}
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) && exitErr.ExitCode() == 1 {
			return false, nil
		}
		return false, runErr
	}
	return false, nil
}

func codexExactOpenRollout(ctx context.Context, pids []int, sessionID string) (string, codexFileIdentity, error) {
	var path string
	var identity codexFileIdentity
	for _, pid := range pids {
		before := inspectCodexNamingProcess(pid)
		if !before.Running || before.InspectError != nil || before.StartToken == "" || before.BootID == "" {
			continue
		}
		rollouts, err := codexOpenRolloutsForDiscovery(ctx, pid)
		if err != nil {
			return "", identity, err
		}
		for _, rollout := range rollouts {
			if filepath.Ext(rollout.Path) != ".jsonl" ||
				(sessionID != "" && !strings.HasSuffix(filepath.Base(rollout.Path), "-"+sessionID+".jsonl")) {
				continue
			}
			if path != "" && (path != rollout.Path || identity != rollout.Identity) {
				return "", codexFileIdentity{}, errCodexThreadNotReady
			}
			path, identity = rollout.Path, rollout.Identity
		}
		if len(rollouts) > 0 {
			after := inspectCodexNamingProcess(pid)
			if !after.Running || after.InspectError != nil || after.StartToken != before.StartToken || after.BootID != before.BootID {
				return "", codexFileIdentity{}, errCodexThreadNotReady
			}
		}
	}
	return path, identity, nil
}

// scanCodexTurn reads only new rollout bytes. A pass is bounded, a partial
// line survives to the next pass, and an oversized line is skipped instead of
// hiding every later turn. Final or invalid evidence stops all further I/O.
func scanCodexTurn(state *codexTurnScan, path string, identity codexFileIdentity, sessionID string, openedAt time.Time) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.final || state.invalid {
		return state.final
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return false
	}
	currentIdentity, err := fileIdentityFromInfo(info)
	if err != nil || currentIdentity != identity {
		state.invalid = true
		return false
	}
	if _, err := file.Seek(state.offset, io.SeekStart); err != nil {
		return false
	}
	chunk, err := io.ReadAll(io.LimitReader(file, codexTurnReadLimit))
	if err != nil || len(chunk) == 0 {
		return false
	}
	state.offset += int64(len(chunk))
	data := append(state.pending, chunk...)
	state.pending = nil
	for len(data) > 0 {
		if state.skipLine {
			newline := bytes.IndexByte(data, '\n')
			if newline < 0 {
				return false
			}
			data = data[newline+1:]
			state.skipLine = false
			continue
		}
		newline := bytes.IndexByte(data, '\n')
		if newline < 0 {
			if len(data) > codexTurnPendingLimit {
				state.skipLine = true
				return false
			}
			state.pending = append([]byte(nil), data...)
			return false
		}
		line := data[:newline]
		data = data[newline+1:]
		if len(line) > codexTurnPendingLimit {
			if state.first {
				state.invalid = true
				return false
			}
			continue
		}
		parsed, ok := codexrollout.ParseRolloutLine(string(line))
		if !ok {
			state.invalid = true
			return false
		}
		if state.first {
			state.first = false
			if parsed.Type != "session_meta" || parsed.ThreadSource != "user" ||
				!codexidentity.ValidThread(parsed.SessionID) || (sessionID != "" && parsed.SessionID != sessionID) {
				state.invalid = true
				return false
			}
		}
		if parsed.Type == "session_meta" && parsed.ThreadSource == "user" &&
			codexidentity.ValidThread(parsed.SessionID) && (sessionID == "" || parsed.SessionID == sessionID) &&
			parsed.TS >= openedAt.UnixMilli() {
			state.final = true
			return true
		}
		if parsed.Type == "event_msg" && parsed.Event == "task_started" && parsed.TurnID != "" &&
			parsed.RootTurnID == parsed.TurnID && parsed.TS >= openedAt.UnixMilli() {
			state.final = true
			return true
		}
	}
	return false
}
