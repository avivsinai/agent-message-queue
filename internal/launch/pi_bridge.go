package launch

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/semver"
)

// PiBridgeRemedy names the documented package installation for a known
// release. Other builds use the repository guide; AMQ changes no Pi setup or
// launched-seat command grammar.
func PiBridgeRemedy(version string) string {
	if parsed, ok := semver.Parse(version); ok && len(parsed.Prerelease) == 0 && !strings.Contains(version, "+") {
		return "run pi install git:github.com/avivsinai/agent-message-queue@v" + strings.TrimPrefix(strings.TrimSpace(version), "v") + ", then restart the Pi seat"
	}
	return "install the AMQ Pi package using integrations/pi/README.md#install, then restart the Pi seat"
}

// PiBridgeNotice describes a declared pi seat whose bridge has not reported.
// Existing bridge evidence wins, even when a fresh liveness file is absent:
// the bridge may not have finished starting yet.
func PiBridgeNotice(path, handle string) string {
	_, err := os.Lstat(filepath.Join(fsq.AgentBase(path, handle), "extensions", "pi-bridge"))
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return ""
	}
	return "AMQ Pi bridge not loaded (no wake or owner channel, no in-place recovery); "
}

func addPiBridgeNotices(request ReconcileRequest, agents []AgentReconcileResult, binding *BindingRecord, journal *LaunchJournal) {
	for i := range agents {
		var cfg *ProjectAgentConfig
		for j := range request.Config.Agents {
			if request.Config.Agents[j].Handle == agents[i].Handle {
				cfg = &request.Config.Agents[j]
				break
			}
		}
		if cfg == nil {
			continue
		}
		adapter := request.Adapters[cfg.Adapter]
		if adapter != nil && adapter.Name() == PiProvider && (bindingHasSeat(binding, cfg.Handle) || journalHasSeat(journal, cfg.Handle)) {
			agents[i].PiBridgeNotice = PiBridgeNotice(request.Root.Base(), cfg.Handle)
		}
	}
}

func bindingHasSeat(binding *BindingRecord, handle string) bool {
	if binding != nil {
		for _, resource := range binding.Resources.Resources {
			if resource.Agent == handle {
				return true
			}
		}
	}
	return false
}

func journalHasSeat(journal *LaunchJournal, handle string) bool {
	if journal != nil {
		for _, agent := range journal.Agents {
			if agent.Handle == handle {
				return true
			}
		}
	}
	return false
}
