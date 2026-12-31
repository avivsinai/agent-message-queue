package cli

import (
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// recordExecIdentity records the process and AMQ identity before coop exec
// becomes the resolved harness, including a declared user alias. Callers skip
// wrappers so the holder is the harness process. A failure only warns: the
// harness still starts.
func recordExecIdentity(resolvedHarness string, env []string) error {
	provider := resolvedHarness
	if !launch.ExecRegistryCoversProvider(provider) {
		return nil
	}
	if err := publishExecIdentity(provider, env); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "amq: warning: could not record the %s session's AMQ identity: %v\n", provider, err)
		return err
	}
	return nil
}

func publishExecIdentity(harness string, env []string) error {
	id := harnessidentity.IdentityFromEnv(env)
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		return err
	}
	start, err := launch.ProcessStartUnix(holder)
	if err != nil {
		return err
	}
	return harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: harness, Holder: holder, StartUnix: start,
		Root: id.Root, BaseRoot: id.BaseRoot, Session: id.Session,
		Me: id.Me, RootID: id.RootID, BaseRootID: id.BaseRootID,
	})
}
