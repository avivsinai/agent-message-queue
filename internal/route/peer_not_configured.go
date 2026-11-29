package route

import (
	"errors"
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// PeerNotConfiguredError is the refusal for a cross-project send or reply
// whose target project has no entry in the peers map of this project's
// .amqrc. It is permanent, not transient: no retry can route the message,
// and a request from a project that is not a peer expires with its
// obligation age. The one remedy is adding the peer's base root to the
// peers map and retrying.
type PeerNotConfiguredError struct {
	// Project is the target project of the unroutable message.
	Project string
	// ConfigPath is the .amqrc whose peers map lacks the project.
	ConfigPath string
}

// Error renders the refusal with the default obligation age. Callers that
// know a project's own obligation setting render Message with it instead.
func (e *PeerNotConfiguredError) Error() string {
	return e.Message(14 * 24 * time.Hour)
}

// Message renders the one-line refusal: the fact, the one remedy, and the
// expiry a request from an unreachable project falls back to. maxAge is the
// obligation age of the receiving project; zero hides the expiry clause.
func (e *PeerNotConfiguredError) Message(maxAge time.Duration) string {
	text := fmt.Sprintf("%q is not a peer of this project (no entry in the peers map of %s), so the message cannot be routed. If that project runs AMQ, add its base root to the peers map and retry; if it does not, a request from it cannot be answered", e.Project, e.ConfigPath)
	if maxAge > 0 {
		text += fmt.Sprintf(" and expires after %d days", int(maxAge/(24*time.Hour)))
	}
	return text + "."
}

// notConfigured returns the typed refusal wrapped in the not-found exit
// code: the peer entry is a resource this project's .amqrc does not have.
func notPeerConfigured(project, configPath string) error {
	return exitcode.WithExitCode(int(exitcode.ExitNotFound),
		&PeerNotConfiguredError{Project: project, ConfigPath: configPath})
}

// PeerNotConfigured reports whether err is the permanent peer-refusal,
// through any wrapping.
func PeerNotConfigured(err error) (*PeerNotConfiguredError, bool) {
	var pec *PeerNotConfiguredError
	if errors.As(err, &pec) {
		return pec, true
	}
	return nil, false
}
