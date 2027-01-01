package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/codexlaunch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/closedroot"
	"golang.org/x/sys/unix"
)

func closeCodexSeat(ctx context.Context, req launch.StopSeatsRequest, item closeStopWakeItem, target *launch.LayoutCloseTarget, stop bool) (string, error) {
	if err := checkCodexClose(ctx, req, item, *target, stop); err != nil {
		return codexCloseRefusal(target, err)
	}
	return "", nil
}

// checkCodexClose repeats the read-only preflight at the point of use. Only
// a full layout close holds the backend that can dispose of the raw terminal.
func checkCodexClose(ctx context.Context, req launch.StopSeatsRequest, item closeStopWakeItem, target launch.LayoutCloseTarget, stop bool) error {
	if ctx == nil || ctx.Err() != nil || stop && req.DryRun {
		return errors.New("the stop deadline or mode does not permit this check")
	}
	if req.Root == nil || req.Root.VerifyBase() != nil || item.ticket == nil {
		return errors.New("the seat's launch root or ticket cannot be verified")
	}
	t, err := launch.LoadExecutionTicket(req.Root, item.handle)
	if err != nil || !reflect.DeepEqual(t, *item.ticket) || t.ExecutionProcess == nil || *t.ExecutionProcess != item.holder {
		return errors.New("the launch ticket or process changed")
	}
	if err := req.CheckCodexTerminal(ctx, t, target); err != nil {
		return err
	}
	root := req.Root.Base()
	wake := inspectWakeLock(root, item.handle)
	if item.kind != closeStopWakeEndsWithSeat || item.expectedGen != wake.Lock.Generation ||
		wake.Status != wakeLockValid || !wake.IdentityConfirmed || !wakeEndsWithSeat(wake.Lock, item.handle, &t) {
		return errors.New("the live terminal wake is not bound to this Codex process")
	}
	hook, err := holdCodexHook(req.Root, t.Handle, stop)
	if err != nil {
		return errors.New("the wait hook is submitting mail or cannot confirm idle delivery")
	}
	if hook != nil {
		defer func() { _ = hook.Close() }()
	}
	// Never let a stalled check outlive the wake's bounded delivery hold.
	held, cancel := context.WithTimeout(ctx, wakeControlHealthTimeout)
	defer cancel()
	until, _ := held.Deadline()
	result := errors.New("the wake could not confirm that message delivery is idle")
	probeWakeDelivery(held, root, t.Handle, wake, func() {
		if result = checkCodexDelivery(req, t); result != nil {
			return
		}
		if result = codexlaunch.CheckIdle(held, req.Root, t); result != nil {
			return
		}
		if result = checkCodexForeground(t, item.holder, wake); result != nil {
			return
		}
		holder, err := launch.HolderOf(item.holder.PID)
		if err != nil || holder != item.holder || holder.PID <= 1 || held.Err() != nil || !time.Now().Before(until) {
			result = errors.New("the exact live Codex process could not be confirmed before the deadline")
			return
		}
		if stop {
			result = unix.Kill(holder.PID, unix.SIGTERM)
		}
	})
	return result
}

// A queued ring needs the exclusive waiter lock. Share it through the
// decision and signal. Older waiters hold it exclusively for their lifetime.
func holdCodexHook(root *fsq.DeliveryRoot, handle string, stop bool) (*os.File, error) {
	name := filepath.Join(fsq.AgentBase("", handle), coopWaitLockFile)
	f, _, err := root.OpenRegularNoFollow(name)
	if errors.Is(err, os.ErrNotExist) {
		if !stop {
			return nil, nil
		}
		if err := root.CreateExclusiveFile(name, nil, 0o600); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		f, _, err = root.OpenRegularNoFollow(name)
	}
	if err != nil {
		return nil, err
	}
	if ok, err := lock.TryLockShared(f); err != nil || !ok {
		_ = f.Close()
		return nil, errors.New("cannot share the waiter lock")
	}
	return f, nil
}

func checkCodexDelivery(req launch.StopSeatsRequest, t launch.ExecutionTicket) error {
	// Remote can submit a turn without ever writing to the terminal.
	bindings, unreadable, err := binding.ListWithUnreadable()
	if err != nil || len(unreadable) != 0 {
		return errors.New("AMQ Remote bindings cannot be verified")
	}
	for _, b := range bindings {
		if !b.Mailbox() && (b.NativeSession == t.ConversationID || b.AppServer.Thread == t.ConversationID) {
			return errors.New("AMQ Remote can deliver work directly to this chat")
		}
	}
	if err := closedroot.CheckIdle(req.Root); err != nil {
		return errors.New("AMQ Remote work in this session is pending or unreadable")
	}
	dir, err := openExistingWakeAgentDir(req.Root.Base(), t.Handle)
	if err != nil {
		return errors.New("the seat's pending questions cannot be checked")
	}
	entries, err := readWakeDialogEntriesInDir(dir)
	if closeErr := dir.Close(); err != nil || closeErr != nil || len(entries) != 0 {
		return errors.New("the seat has a pending or unreadable question")
	}
	return nil
}

func checkCodexForeground(t launch.ExecutionTicket, holder launch.HolderIdentity, wake wakeLockInspection) error {
	entry, found, err := harnessidentity.LookupProcess(holder)
	if err != nil || !found || !entry.Current || entry.Record.Harness != harness.Codex ||
		entry.Record.RootID != t.SessionIdentity || entry.Record.Root != t.SessionRoot || entry.Record.Me != t.Handle {
		return errors.New("the seat no longer owns this Codex process")
	}
	pid := holder.PID
	executable, err := launch.ProcessExecutable(pid)
	if err != nil || executable != t.ProviderExecutable || launch.ValidateProviderExecutable(t) != nil {
		return errors.New("the native Codex executable changed")
	}
	expected, err := launch.ResolveExecutionArgv(t, nil)
	if args, readErr := launch.ProcessArgs(pid); err != nil || readErr != nil || !slices.Equal(args, expected) {
		return errors.New("the running Codex command does not match the launch")
	}
	if cwd, err := launch.ProcessCwd(pid); err != nil || cwd != t.Cwd {
		return errors.New("the running Codex folder changed")
	}
	return checkCodexTTY(pid, wake)
}

func checkCodexTTY(pid int, wake wakeLockInspection) error {
	var tty unix.Stat_t
	if unix.Lstat(wake.Lock.TTY, &tty) != nil || tty.Mode&unix.S_IFMT != unix.S_IFCHR ||
		tty.Rdev == darwinNoControllingTerminal || !wake.Process.ControllingTerminalKnown ||
		!wake.Process.HasControllingTerminal || wake.Process.ControllingTerminalDevice != tty.Rdev {
		return errors.New("the wake's terminal device changed")
	}
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.tty", int(tty.Rdev))
	if err != nil {
		return errors.New("the terminal process list is unavailable")
	}
	foreground, serving := false, false
	for _, proc := range procs {
		if proc.Proc.P_stat == darwinProcessStateZombie {
			continue
		}
		switch int(proc.Proc.P_pid) {
		case pid:
			foreground = proc.Eproc.Tdev == tty.Rdev && proc.Eproc.Pgid > 0 && proc.Eproc.Pgid == proc.Eproc.Tpgid
		case wake.Lock.PID:
			serving = proc.Eproc.Tdev == tty.Rdev
		default:
			return errors.New("another program shares this terminal")
		}
	}
	if !foreground {
		return errors.New("the terminal does not show Codex in the foreground")
	}
	if !serving {
		return errors.New("the wake is no longer on the terminal")
	}
	return nil
}
