package launch

import (
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

// IdentityEnvKeys are the variables that make up an AMQ participant
// identity.
var IdentityEnvKeys = []string{
	sessionpin.EnvRoot, sessionpin.EnvBaseRoot, sessionpin.EnvSession,
	sessionpin.EnvMe, sessionpin.EnvRootID, sessionpin.EnvBaseRootID,
}

// Identity is an AMQ participant identity: the values of IdentityEnvKeys.
// A store that records an identity for a harness session embeds it, so the
// fields have one JSON form.
type Identity struct {
	Root       string `json:"root"`
	BaseRoot   string `json:"base_root"`
	Session    string `json:"session,omitempty"`
	Me         string `json:"me"`
	RootID     string `json:"root_id"`
	BaseRootID string `json:"base_root_id"`
}

// IdentityFromEnv reads the identity variables from env, a list of
// KEY=value entries; the first entry of a key wins.
func IdentityFromEnv(env []string) Identity {
	get := func(key string) string {
		prefix := key + "="
		for _, entry := range env {
			if v, ok := strings.CutPrefix(entry, prefix); ok {
				return v
			}
		}
		return ""
	}
	return Identity{
		Root: get(sessionpin.EnvRoot), BaseRoot: get(sessionpin.EnvBaseRoot),
		Session: get(sessionpin.EnvSession), Me: get(sessionpin.EnvMe),
		RootID: get(sessionpin.EnvRootID), BaseRootID: get(sessionpin.EnvBaseRootID),
	}
}

// Env returns the identity as the value of each of IdentityEnvKeys.
func (id Identity) Env() map[string]string {
	return map[string]string{
		sessionpin.EnvRoot: id.Root, sessionpin.EnvBaseRoot: id.BaseRoot,
		sessionpin.EnvSession: id.Session, sessionpin.EnvMe: id.Me,
		sessionpin.EnvRootID: id.RootID, sessionpin.EnvBaseRootID: id.BaseRootID,
	}
}
