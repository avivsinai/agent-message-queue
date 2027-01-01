package codexlaunch

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/codex"
)

// CheckIdle uses the seat's home and server, which may differ from the
// caller's. The saved conversation can predate the current launch on resume.
func CheckIdle(ctx context.Context, root *fsq.DeliveryRoot, ticket launch.ExecutionTicket) error {
	remote := launch.CodexDaemonSocket(ticket)
	if ticket.Provider != launch.CodexProvider || !ticket.PreSpawnAcquire || remote == "" {
		return errors.New("the launch did not bind a local Codex server")
	}
	home, err := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(remote)))
	if err != nil || !verifiedDaemonLink(remote) {
		return errors.New("the local Codex server link cannot be verified")
	}
	socket, err := codex.ControlSocket(home)
	if err != nil || !sameDirectory(filepath.Dir(remote), filepath.Dir(socket)) || filepath.Base(remote) != filepath.Base(socket) {
		return errors.New("the local Codex server socket changed")
	}
	target, err := daemonLinkTarget(socket)
	if err != nil {
		return errors.New("the private Codex server address is unavailable")
	}
	record, err := harnessidentity.CodexLookup(ticket.ConversationID, home)
	if err != nil || record.Me != ticket.Handle || record.Root != ticket.SessionRoot || record.RootID != ticket.SessionIdentity {
		return errors.New("the Codex thread no longer holds this seat")
	}
	capture, err := resumedCapture(root, ticket)
	if err != nil || capture.Source != launch.CodexDaemonThreadV1 || capture.Socket != socket {
		return errors.New("the saved chat does not match the local Codex server")
	}
	return codex.CheckThreadIdle(ctx, target, ticket.ConversationID, ticket.Cwd, func(pid int) error {
		daemon, err := launch.HolderOf(pid)
		if err != nil || launch.ValidateCodexDaemonEndpoint(root, ticket, socket, daemon) != nil {
			return errors.New("the Codex server process does not match the launch")
		}
		return nil
	})
}
