package launch

import (
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
)

// IdentityEnvKeys are the variables that make up an AMQ participant
// identity.
var IdentityEnvKeys = harnessidentity.IdentityEnvKeys

// Identity is an AMQ participant identity: the values of IdentityEnvKeys.
// A store that records an identity for a harness session embeds it, so the
// fields have one JSON form.
type Identity = harnessidentity.Identity

// IdentityFromEnv reads the identity variables from env, a list of
// KEY=value entries; the first entry of a key wins.
func IdentityFromEnv(env []string) Identity {
	return harnessidentity.IdentityFromEnv(env)
}
