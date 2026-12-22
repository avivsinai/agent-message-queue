package cli

import (
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// recordExecIdentity records, before coop exec becomes a Claude Code or Codex
// process, the pid and start it will keep and the AMQ identity in env, so a
// reader can join per-process harness state or prove a hook runs under that
// launch. A failure only warns: the harness still starts.
func recordExecIdentity(binaryPath string, env []string) {
	provider := launch.ProviderForExecutable(binaryPath)
	if provider != launch.ClaudeProvider && provider != launch.CodexProvider && provider != launch.AgyProvider {
		return
	}
	if err := publishExecIdentity(provider, env); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "amq: warning: could not record the %s session's AMQ identity: %v\n", provider, err)
	}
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
