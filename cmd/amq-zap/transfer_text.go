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
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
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
	First  string `json:"first,omitempty"`   // Before Next, on this computer.
	// Settled is the newest push that the owner ended only on this computer.
	// Without To, Next ends it on the other computer, when that one is back.
	Settled string `json:"settled_transfer,omitempty"`
	text    string
}

func findQueueMove(m zapgate.Marker, g zapgate.Gate) *queueMove {
	seen, err := zaptx.Observe(m, g)
	if errors.Is(err, zaptx.ErrBusy) {
		return findOpenTransfer(m, g, seen.Pending)
	}
	if err != nil {
		return nil
	}
	moved := &queueMove{}
	if len(seen.Settled) > 0 {
		moved.Settled = seen.Settled[0].Tx
		moved.Next = settledCommand(m.RootPath, moved.Settled)
		var steps []string
		for _, push := range seen.Settled {
			steps = append(steps, settledStep(m.RootPath, push))
		}
		moved.text = strings.Join(steps, "\n")
	}
	if !seen.Surrendered || seen.LastPeer == "" {
		if moved.Settled == "" {
			return nil
		}
		return moved
	}
	moved.To, moved.Next = seen.LastPeer, ""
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

// findOpenTransfer names the next step on the computer that started the
// transfer: a push starts on the source and a pull on the destination. It takes
// no lock, because a running transfer holds control.lock while it waits.
func findOpenTransfer(m zapgate.Marker, g zapgate.Gate, view zaptx.View) *queueMove {
	if view.Pull == (view.Role == zaptx.Destination) {
		return &queueMove{Open: view.Tx, Next: recoveryCommand(m.RootPath, g, view)}
	}
	slot, err := zapslot.Load(m.Env)
	if err != nil {
		return nil
	}
	open := &queueMove{Open: view.Tx, NextOn: slot.PeerHostID}
	// Until this computer has the files of a push, its record does not show
	// if the source must recover or abort.
	if view.Pull || view.Phase != "begin" {
		open.Next = "amq-zap recover --slot " + m.Env + " " + view.Tx
	}
	if g.Reason == zapgate.ReasonManualPause {
		open.First = resumeCommand(m.RootPath)
	}
	return open
}

func settledCommand(root, tx string) string {
	return "amq-zap recover --root " + hookfile.ShellQuote(root) + " " + tx
}

// slotAddCommand registers a slot again. The workspace is quoted or a placeholder.
func slotAddCommand(env, root, workspace, control, peer string) string {
	return fmt.Sprintf("amq-zap slot add %s --root %s --workspace %s --control %s --peer %s",
		env, hookfile.ShellQuote(root), workspace, hookfile.ShellQuote(control), peer)
}

// settledStep says how a push that the owner settled here ends on the other
// computer. Without that computer there is nothing left to do, and a computer that
// never got the transfer does not need it either.
func settledStep(root string, push zaptx.SettledPush) string {
	return "Transfer " + push.Tx + " is settled only on this computer. When " + push.Peer + " is back and its status shows this transfer, run " + settledCommand(root, push.Tx)
}

// nameSettled adds that step to the refusal of a computer that still holds a
// transfer.
func nameSettled(root, peer string, seen zaptx.Observation, cause error) error {
	var refusal *zapwire.Refusal
	i := slices.IndexFunc(seen.Settled, func(push zaptx.SettledPush) bool { return push.Peer == peer })
	if i < 0 || !errors.As(cause, &refusal) || refusal.Code != "UNSETTLED_STATE" {
		return cause
	}
	return fmt.Errorf("%w\n%s", cause, settledStep(root, seen.Settled[i]))
}

func resumeCommand(root string) string {
	return "amq-zap resume --root " + hookfile.ShellQuote(root)
}

// recoveryCommand is the command that finishes or cancels an interrupted
// transfer on this computer. A manual pause refuses both, so it ends first. It
// also takes the gate generation that a recorded fence needs, so during and
// after a pause such a push can only be cancelled.
func recoveryCommand(root string, g zapgate.Gate, view zaptx.View) string {
	paused := g.Reason == zapgate.ReasonManualPause
	op, first := "recover", ""
	if view.Role == zaptx.Source && (!isSourceRecoveryPhase(view) || view.Phase == "fenced" && (paused || view.Next == "abort")) {
		op = "abort"
	}
	if paused {
		first = resumeCommand(root) + " && "
	}
	return first + "amq-zap " + op + " --root " + hookfile.ShellQuote(root) + " " + view.Tx
}

func (m *queueMove) String() string {
	if m.Settled != "" && m.To == "" {
		return m.text
	}
	text, purpose := "As far as this computer knows, the project is now on "+m.To+".", " To bring it back,"
	if m.Open != "" {
		text, purpose = "Transfer "+m.Open+" is not finished.", " If its command does not run any more,"
	}
	if m.First != "" {
		purpose += " run " + m.First + " here. Then"
	}
	switch {
	case m.NextOn != "" && m.Next == "":
		if m.First != "" {
			text += purpose + " the status of the project on " + m.NextOn + " names the next step."
			break
		}
		text += " The status of the project on " + m.NextOn + " names the next step."
	case m.NextOn != "":
		text += purpose + " run this on " + m.NextOn + ": " + m.Next
	case m.Next != "":
		text += purpose + " run " + m.Next
	}
	if m.text != "" {
		text += "\n" + m.text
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
	view, err := zaptx.Read(root, tx)
	if err != nil {
		view = zaptx.View{Tx: tx}
	}
	g, _, _ := zapgate.Status(root) // Without a gate, name only the recovery.
	step := "Run " + recoveryCommand(root, g, view)
	if view.Phase == "aborted" && view.Next == "none" {
		step = "The transfer is cancelled. Settle the cause, then run " + retry
		if strings.Contains(cause.Error(), "PARKED_DIVERGED: ") {
			step = "The transfer is cancelled. The closed copy on " + parked + " is not as it was when the project moved away. Restore it as the section \"Resolve PARKED_DIVERGED\" of the amq-zap README shows, then run " + retry
		}
	}
	return fmt.Errorf("transfer %s: %w\n%s", tx, cause, step)
}
