package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

const noHandoffHelp = `  --no-handoff SEAT or --no-handoff session/NAME:SEAT
                   move this mailbox without a handoff note (repeatable)
`

// zapHelp is the --help text of each transfer command.
var zapHelp = map[string]string{
	"plan": `usage: amq-zap plan ENV --to HOST [--no-handoff MAILBOX ...] [--json]

Check if the project can move to HOST. Changes nothing on either computer.

  --to HOST        host ID of the other computer (required)
` + noHandoffHelp,
	"push": `usage: amq-zap push ENV --to HOST [--no-handoff MAILBOX ...] [--json]

Move the project from this computer to HOST.

  --to HOST        host ID of the other computer (required)
` + noHandoffHelp,
	"pull": `usage: amq-zap pull ENV --from HOST [--json]

Bring the project back to this computer from HOST.

  --from HOST      host ID of the computer that has the project (required)
`,
	"status": `usage: amq-zap status --root DIR [--tx TX] [--json]

Show the queue gate and where the project is. With --tx, show one transfer.
Changes nothing.

  --root DIR       queue folder of the project (required)
  --tx TX          transfer ID
`,
	"recover": `usage: amq-zap recover --root DIR TX [--json]
       amq-zap recover --slot ENV TX [--json]

Finish or cancel the interrupted transfer TX, as its record decides.

  --root DIR       queue folder of the project
  --slot ENV       registered name of the project, instead of --root
`,
	"abort": `usage: amq-zap abort --root DIR TX [--settle-local] [--json]

Cancel the transfer TX. A transfer that is already granted cannot be cancelled.

  --root DIR       queue folder of the project (required)
  --settle-local   cancel on this computer alone, after a confirmation in the
                   terminal; only if the other computer is permanently gone
`,
}

func zapCommandHelp(args []string) string {
	if slices.Contains(args[1:], "--help") || slices.Contains(args[1:], "-h") {
		if help := zapHelp[args[0]]; help != "" {
			return help + "  --json           print one JSON object\n"
		}
	}
	return ""
}

// queueMove says where a surrendered queue went and which command returns it,
// or which transfer is not finished and which command finishes it. The first is
// the last move that this computer took part in, so a later move between other
// computers does not show.
type queueMove struct {
	To     string `json:"moved_to,omitempty"`
	Open   string `json:"open_transfer,omitempty"`
	Next   string `json:"next,omitempty"`
	NextOn string `json:"next_on,omitempty"` // Empty means this computer.
}

func findQueueMove(m zapgate.Marker, g zapgate.Gate) *queueMove {
	seen, err := zaptx.Observe(m, g)
	if errors.Is(err, zaptx.ErrBusy) {
		return findOpenTransfer(m, seen.Pending)
	}
	if err != nil || !seen.Surrendered || seen.LastPeer == "" {
		return nil
	}
	moved := &queueMove{To: seen.LastPeer}
	_, err = bridge.LoadDialConfig(m.RootPath, moved.To)
	if err == nil {
		moved.Next = transferCommand("pull", m.Env, "--from", moved.To, nil)
	} else if local, hostErr := bridge.LoadHostID(m.RootPath); errors.Is(err, bridge.ErrDialNotConfigured) && hostErr == nil {
		// Only one of the two computers needs a dial, so the other one starts
		// every transfer.
		moved.Next, moved.NextOn = transferCommand("push", m.Env, "--to", local, nil), moved.To
	}
	return moved
}

// findOpenTransfer names the recovery on the computer that started tx: a push
// starts on the source and a pull on the destination.
func findOpenTransfer(m zapgate.Marker, tx string) *queueMove {
	view, err := zaptx.Read(m.RootPath, tx)
	if err != nil || view.Next == "none" {
		return nil
	}
	if view.Pull == (view.Role == zaptx.Destination) {
		return &queueMove{Open: tx, Next: "amq-zap recover --root " + hookfile.ShellQuote(m.RootPath) + " " + tx}
	}
	slot, err := zapslot.Load(m.Env)
	if err != nil {
		return nil
	}
	return &queueMove{Open: tx, Next: "amq-zap recover --slot " + m.Env + " " + tx, NextOn: slot.PeerHostID}
}

func (m *queueMove) String() string {
	text, purpose := "As far as this computer knows, the project is now on "+m.To+".", " To bring it back,"
	if m.Open != "" {
		text, purpose = "Transfer "+m.Open+" is not finished.", " If its command does not run any more,"
	}
	switch {
	case m.NextOn != "":
		text += purpose + " run this on " + m.NextOn + ": " + m.Next
	case m.Next != "":
		text += purpose + " run " + m.Next
	}
	return text
}

// transferCommand is the command that starts a transfer, as the user types it.
func transferCommand(op, env, direction, peer string, waivers map[zapstate.Handoff]bool) string {
	var waived []string
	for mailbox := range waivers {
		name := mailbox.Seat
		if mailbox.Root != "base" {
			name = mailbox.Root + ":" + mailbox.Seat
		}
		waived = append(waived, " --no-handoff "+name)
	}
	slices.Sort(waived)
	return "amq-zap " + op + " " + env + " " + direction + " " + peer + strings.Join(waived, "")
}

// transferFailure adds the next step on this computer to a failed transfer.
// retry starts the transfer again and parked names the computer that holds the
// closed copy.
func transferFailure(root, tx, parked, retry string, cause error) error {
	step := "Run amq-zap recover --root " + hookfile.ShellQuote(root) + " " + tx
	view, err := zaptx.Read(root, tx)
	switch {
	case err != nil:
	case view.Phase == "aborted" && view.Next == "none":
		step = "The transfer is cancelled. Settle the cause, then run " + retry
		if strings.Contains(cause.Error(), "PARKED_DIVERGED: ") {
			step = "The transfer is cancelled. The closed copy on " + parked + " is not as it was when the project moved away. Restore it as the section \"Resolve PARKED_DIVERGED\" of the amq-zap README shows, then run " + retry
		}
	case view.Role == zaptx.Source && !isSourceRecoveryPhase(view):
		step = "Run amq-zap abort --root " + hookfile.ShellQuote(root) + " " + tx
	}
	return fmt.Errorf("transfer %s: %w\n%s", tx, cause, step)
}
