package cli

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/claudeidentity"
	"github.com/avivsinai/agent-message-queue/internal/codexidentity"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	claude "github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/roster"
)

type ownerChannelStatus struct {
	Board string `json:"board"`
	Phone string `json:"phone"`
	Fix   string `json:"fix,omitempty"`
}

func inspectOwnerChannel(root, baseRoot, me string) ownerChannelStatus {
	status := ownerChannelStatus{Board: ownerChannelBoardStatus(baseRoot), Phone: "none"}
	if ownerChannelPhoneLive(root, me) {
		status.Phone = "live"
	}
	var fixes []string
	if status.Board != "served" {
		fixes = append(fixes, "start amq-board serve")
	}
	if status.Phone != "live" {
		fixes = append(fixes, "connect this session with /amq-remote for phone delivery")
	}
	status.Fix = strings.Join(fixes, "; ")
	return status
}

func ownerChannelBoardStatus(baseRoot string) string {
	digest, err := board.StoreDigestForBase(baseRoot)
	if err != nil {
		return "not served"
	}
	home, err := amqhome.Dir()
	if err != nil {
		return "not served"
	}
	dir := filepath.Join(home, "board")
	record, ok := board.ReadServeRecord(filepath.Join(dir, "serve.json"))
	if ok && ownerChannelServeMatches(record, digest) {
		return "served"
	}
	otherStore := ok && record.PID > 0 && inspectWakeProcess(record.PID).Running && record.StoreDigest != "" && record.StoreDigest != digest
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || name == "serve.json" || !strings.HasPrefix(name, "serve.") || !strings.HasSuffix(name, ".json") {
				continue
			}
			candidate, ok := board.ReadServeRecord(filepath.Join(dir, name))
			if !ok {
				continue
			}
			if ownerChannelServeMatches(candidate, digest) {
				return "served"
			}
			if candidate.PID > 0 && inspectWakeProcess(candidate.PID).Running && candidate.StoreDigest != "" && candidate.StoreDigest != digest {
				otherStore = true
			}
		}
	}
	if otherStore {
		return "not served (other store)"
	}
	return "not served"
}

func ownerChannelServeMatches(record board.ServeRecord, digest string) bool {
	return record.StoreDigest != "" && record.StoreDigest == digest && record.PID > 0 && inspectWakeProcess(record.PID).Running
}

func ownerChannelDoctorChecks(root, ambientRoot string) []doctorCheck {
	declared := map[string]bool{}
	for _, declarations := range roster.For(root, opsDeclarationBase(root, ambientRoot)) {
		for _, handle := range declarations.Agents {
			record, err := agentidentity.Read(root, handle)
			if err == nil && (record.Harness == harness.Claude || record.Harness == harness.Codex) {
				declared[record.Harness] = true
			}
		}
	}
	rows := make([]doctorCheck, 0, len(declared))
	for _, item := range []struct {
		name   string
		label  string
		remedy string
	}{
		{name: harness.Claude, label: "Claude", remedy: "amq coop install-hooks"},
		{name: harness.Codex, label: "Codex", remedy: "amq coop install-hooks --harness codex"},
	} {
		if !declared[item.name] {
			continue
		}
		row := doctorCheck{Name: item.label + " owner channel", Status: "warn", Message: "not offered; missing wait and wake; install: " + item.remedy}
		if ownerChannelWaitHooksInstalled(item.name) {
			row.Status = "ok"
			row.Message = "post, wait, wake"
		}
		rows = append(rows, row)
	}
	return rows
}

func ownerChannelWaitHooksInstalled(name string) bool {
	home, homeErr := os.UserHomeDir()
	bin, binErr := os.Executable()
	if homeErr != nil || binErr != nil {
		return false
	}
	var path string
	var expected []hookfile.CommandHook
	if name == harness.Codex {
		var err error
		path, err = codexCoopHooksPath()
		if err != nil {
			return false
		}
		expected = codexCoopHooks(bin, codexidentity.ThreadsDir(home))
	} else {
		path = claude.SettingsPath(home)
		expected = coopHooks(bin, claudeidentity.SessionsDir(home))
	}
	wait := make([]hookfile.CommandHook, 0, 2)
	for _, candidate := range expected {
		if verb := coopHookVerb(candidate.Command); verb == "wait" || verb == "codex-wait" {
			wait = append(wait, candidate)
		}
	}
	problems, owned, err := coopHookState(path, wait)
	return err == nil && len(wait) > 0 && owned == len(wait) && len(problems) == 0
}

func ownerChannelPhoneLive(root, me string) bool {
	bindings, err := binding.List()
	if err != nil {
		return false
	}
	for _, candidate := range bindings {
		if !candidate.Mailbox() || candidate.Handle != me || filepath.Clean(candidate.Root) != filepath.Clean(root) {
			continue
		}
		state, _ := candidate.Liveness()
		if state == binding.Live {
			return true
		}
	}
	return false
}
