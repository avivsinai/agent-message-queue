//go:build darwin || linux

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

var (
	codexTurnProcessParents = codexProcessParents
	codexTurnOpenRollouts   = codexOpenRolloutsForPID
	codexTurnInspectProcess = inspectCodexNamingProcess
)

// codexEmbeddedTurnStarted reports provider-owned first-turn evidence for an
// embedded Codex launch. A daemon thread is deliberately excluded: its shared
// control socket lets another client start a turn on the same thread.
func codexEmbeddedTurnStarted(marker wakeDialogMarker) bool {
	if marker.Harness != launch.CodexProvider || marker.SessionID == "" || marker.Launch == nil || marker.OpenedAt == "" {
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
	path, identity, err := codexEmbeddedRollout(marker)
	if err != nil || path == "" {
		return false
	}
	return codexRolloutHasTurnStarted(path, marker.SessionID, openedAt, identity)
}

func codexEmbeddedRollout(marker wakeDialogMarker) (string, codexFileIdentity, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	parents, err := codexTurnProcessParents(ctx)
	if err != nil {
		return "", codexFileIdentity{}, err
	}
	descendants := codexDescendantPIDs(marker.Launch.PID, parents)
	path, identity, err := codexExactOpenRollout(ctx, descendants, marker.SessionID)
	if err != nil || path == "" {
		return "", codexFileIdentity{}, err
	}
	owned := make(map[int]bool, len(descendants))
	for _, pid := range descendants {
		owned[pid] = true
	}
	// Once the exact rollout exists, a second process holding it makes the
	// turn ambiguous. Only Codex/Node candidates need an fd inspection.
	for pid := range parents {
		if owned[pid] {
			continue
		}
		info := codexTurnInspectProcess(pid)
		name := info.ExecutablePath
		if name == "" {
			name = info.Executable
		}
		name = strings.ToLower(filepath.Base(name))
		if name != "codex" && name != "node" && name != "nodejs" {
			continue
		}
		rollouts, err := codexTurnOpenRollouts(ctx, pid)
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

func codexExactOpenRollout(ctx context.Context, pids []int, sessionID string) (string, codexFileIdentity, error) {
	var path string
	var identity codexFileIdentity
	for _, pid := range pids {
		rollouts, err := codexTurnOpenRollouts(ctx, pid)
		if err != nil {
			return "", identity, err
		}
		for _, rollout := range rollouts {
			if !strings.HasSuffix(filepath.Base(rollout.Path), "-"+sessionID+".jsonl") {
				continue
			}
			if path != "" && (path != rollout.Path || identity != rollout.Identity) {
				return "", codexFileIdentity{}, errCodexThreadNotReady
			}
			path, identity = rollout.Path, rollout.Identity
		}
	}
	return path, identity, nil
}

func codexRolloutHasTurnStarted(path, sessionID string, openedAt time.Time, expected codexFileIdentity) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return false
	}
	identity, err := fileIdentityFromInfo(info)
	if err != nil || identity != expected {
		return false
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 2<<20)
	first := true
	for scanner.Scan() {
		var record struct {
			Type    string `json:"type"`
			Payload struct {
				ID           string `json:"id"`
				ThreadSource string `json:"thread_source"`
				Type         string `json:"type"`
				TurnID       string `json:"turn_id"`
				RootTurnID   string `json:"root_turn_id"`
				StartedAt    string `json:"started_at"`
			} `json:"payload"`
		}
		if json.Unmarshal(scanner.Bytes(), &record) != nil {
			return false
		}
		if first {
			first = false
			if record.Type != "session_meta" || record.Payload.ID != sessionID || record.Payload.ThreadSource != "user" {
				return false
			}
			continue
		}
		if record.Type != "event_msg" || record.Payload.Type != "turn_started" || record.Payload.TurnID == "" || record.Payload.RootTurnID != record.Payload.TurnID || record.Payload.StartedAt == "" {
			continue
		}
		startedAt, err := time.Parse(time.RFC3339Nano, record.Payload.StartedAt)
		if err == nil && !startedAt.Before(openedAt) {
			return true
		}
	}
	return false
}
