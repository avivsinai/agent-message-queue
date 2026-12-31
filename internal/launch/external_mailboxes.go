package launch

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

// ExternalMailboxes holds only the declaration facts needed for wake guidance.
type ExternalMailboxes struct {
	handles []string
}

// ReadExternalMailboxes consults the project that owns the queue. A check
// may run from a different project, so never infer membership from the cwd.
func ReadExternalMailboxes(base string) ExternalMailboxes {
	if !filepath.IsAbs(base) {
		return ExternalMailboxes{}
	}
	project, err := (route.Walker{}).FindAmqrcForRoot(base)
	if err != nil || project.QueueRoot() == "" || !route.SameCleanPath(project.QueueRoot(), base) {
		return ExternalMailboxes{}
	}
	path := filepath.Join(project.Dir, ".amq", "launch.json")
	data, err := fsq.ReadRegularNoFollowBounded(path, 1<<20)
	if err != nil {
		return ExternalMailboxes{}
	}
	cfg, err := ParseProjectConfig(path, data)
	if err != nil {
		return ExternalMailboxes{}
	}
	return ExternalMailboxes{handles: cfg.External}
}

// ClaudeJoinHint names only the external handles in a wake notice.
func (m ExternalMailboxes) ClaudeJoinHint(session string, handles ...string) string {
	// Projects sharing the queue can have different defaults.
	if session != "" && !route.CanonicalName(session) {
		return ""
	}
	var commands []string
	for _, handle := range handles {
		if !slices.Contains(m.handles, handle) {
			continue
		}
		if session == "" {
			commands = append(commands, "`amq wake check --me "+handle+" --session <name>`")
		} else {
			commands = append(commands, "`amq coop join --me "+handle+" --session "+session+"`")
		}
	}
	if len(commands) == 0 {
		return ""
	}
	if session == "" {
		return " A Claude Code chat joins a named session, so the operator can check that session with " + strings.Join(commands, " or ") + "."
	}
	return " For a Claude Code chat, the operator can run `amq coop install-hooks` once, start a new session in this project, then run " + strings.Join(commands, " or ") + " inside the chat."
}
