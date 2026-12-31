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

// Unwoken returns the declared external handles for which woken is false.
func (m ExternalMailboxes) Unwoken(woken func(handle string) bool) []string {
	return slices.DeleteFunc(slices.Clone(m.handles), woken)
}

// ClaudeJoinHint names only the external handles in a wake notice.
func (m ExternalMailboxes) ClaudeJoinHint(session string, handles ...string) string {
	// Projects sharing the queue can have different defaults.
	if session != "" && !route.CanonicalName(session) {
		return ""
	}
	var matched []string
	for _, handle := range handles {
		if slices.Contains(m.handles, handle) {
			matched = append(matched, handle)
		}
	}
	if len(matched) == 0 {
		return ""
	}
	if session == "" {
		var commands []string
		for _, handle := range matched {
			commands = append(commands, "`amq wake check --me "+handle+" --session <name>`")
		}
		return " A Claude Code chat joins a named session, so the operator can check that session with " + strings.Join(commands, " or ") + "."
	}
	return " For a Claude Code chat, the operator can " + claudeJoinSteps(session, matched) + "."
}

// ClaudeJoinAdvice says how mail comes to wake a Claude Code chat that uses an
// external mailbox. An empty session means that none is chosen yet. Several
// handles share one sentence with a placeholder.
func ClaudeJoinAdvice(session string, handles ...string) string {
	if len(handles) > 1 {
		handles = []string{"<handle>"}
	}
	lead := "For a Claude Code chat to be woken by mail"
	if session == "" {
		session, lead = "<name>", lead+" in a named session"
	}
	return lead + ", " + claudeJoinSteps(session, handles) + "."
}

func claudeJoinSteps(session string, handles []string) string {
	var commands []string
	for _, handle := range handles {
		commands = append(commands, "`amq coop join --me "+handle+" --session "+session+"`")
	}
	return "run `amq coop install-hooks` once, start a new session in this project, then run " + strings.Join(commands, " or ") + " inside the chat"
}
