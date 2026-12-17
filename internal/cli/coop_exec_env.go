package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

// absoluteSessionRoot resolves root against the current working directory at
// session start. This is the single point where a coop session's mailbox
// identity is frozen; everything downstream must see an absolute path.
func absoluteSessionRoot(root string) (string, error) {
	return filepath.Abs(root)
}

func coopSessionIdentity(root, requestedSession, requestedRoot string) string {
	if requestedSession != "" {
		return requestedSession
	}
	if requestedRoot == "" {
		return defaultSessionName
	}
	return inferredSessionIdentity(root)
}

func buildCoopExecEnvironment(base []string, root, me, session string) []string {
	env := setEnvVar(base, envRoot, root)
	env = setEnvVar(env, envMe, me)
	env = setEnvVar(env, sessionguard.ManagedSessionEnv, "1")
	baseRoot := root
	if session != "" {
		baseRoot = filepath.Dir(root)
	}
	env = setEnvVar(env, envBaseRoot, baseRoot)
	env = setEnvVar(env, envSession, session)
	rootID, baseRootID := treeIdentityTokens(root, baseRoot)
	env = setOrUnsetEnvVar(env, envRootID, rootID)
	return setOrUnsetEnvVar(env, envBaseRootID, baseRootID)
}

// withDirectSeatHostOwner gives a direct no-wake hook the same process
// authority a wake lock would supply. Managed launches and wake-owning seats
// never inherit this fallback.
func withDirectSeatHostOwner(env []string, root, me string, owner wakeOwner, directNoWake bool) ([]string, error) {
	env = unsetEnvVar(env, envSeatHostOwner)
	if !directNoWake {
		return env, nil
	}
	record := seatHostOwner{
		Root: root, Handle: me,
		Holder: launch.LocalHolder(owner.PID, owner.ProcessStart, owner.BootID),
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	return setEnvVar(env, envSeatHostOwner, string(raw)), nil
}

func setOrUnsetEnvVar(env []string, key, value string) []string {
	if value == "" {
		return unsetEnvVar(env, key)
	}
	return setEnvVar(env, key, value)
}

// setEnvVar sets or replaces an environment variable in a slice.
func setEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	for i, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func unsetEnvVar(env []string, key string) []string {
	prefix := key + "="
	out := env[:0]
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return out
}
