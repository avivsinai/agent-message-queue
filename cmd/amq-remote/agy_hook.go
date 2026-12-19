package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agyidentity"
	"github.com/avivsinai/agent-message-queue/internal/execidentity"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	remoteagy "github.com/avivsinai/agent-message-queue/internal/remote/agy"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
)

type agyOwnerBinding struct {
	root, seat, target, instance, conversation string
	holder                                     launch.HolderIdentity
}

type agyIdentityResolver struct {
	lookupProcess  func(launch.HolderIdentity) (execidentity.Entry, bool, error)
	currentBinding func(string, string, string, string) (agyidentity.BindingRecord, bool, error)
	readOwner      func(string, string) (launch.HolderIdentity, bool)
	inspectHolder  func(launch.HolderIdentity) (launch.LeaseState, string)
	directChild    func(launch.HolderIdentity, launch.HolderIdentity) bool
	relayMode      func() bool
}

var agyCaptureGOOS = runtime.GOOS

var liveAgyIdentity = agyIdentityResolver{
	lookupProcess:  execidentity.LookupProcess,
	currentBinding: agyidentity.CurrentBinding,
	readOwner:      wakelock.ReadOwner,
	inspectHolder:  launch.InspectHolder,
	directChild:    launch.DirectChild,
	relayMode:      func() bool { return os.Getenv("AGY_CLI_OSC7501") == "on" },
}

func sameAgyProcess(a, b launch.HolderIdentity) bool {
	return a.PID > 0 && a.PID == b.PID && a.ProcessStart != "" && a.ProcessStart == b.ProcessStart && launch.CompareBootID(a.BootID, b.BootID) == launch.BootIDMatch
}

func (r agyIdentityResolver) resolve(parent, child launch.HolderIdentity, conversation string) (agyOwnerBinding, error) {
	if state, _ := r.inspectHolder(parent); state != launch.LeaseValid || !r.directChild(parent, child) {
		return agyOwnerBinding{}, errors.New("agy prompt parent is not the live direct parent")
	}
	entry, current, err := r.lookupProcess(parent)
	if err != nil || !current || entry.Record.Harness != "agy" {
		if r.relayMode != nil && r.relayMode() {
			return agyOwnerBinding{}, errors.New("agy OSC relay mode is unsupported for owner capture; unset AGY_CLI_OSC7501 or use a direct launch")
		}
		return agyOwnerBinding{}, errors.New("agy prompt parent has no current AMQ exec identity")
	}
	record := entry.Record
	owner, ok := r.readOwner(record.Root, record.Me)
	if !ok || !sameAgyProcess(owner, parent) {
		return agyOwnerBinding{}, errors.New("agy prompt parent is not the seat's live wake owner")
	}
	binding, current, err := r.currentBinding(record.Root, record.RootID, record.Me, conversation)
	if err != nil || !current || binding.Root != record.Root || binding.BaseRoot != record.BaseRoot || binding.Me != record.Me {
		return agyOwnerBinding{}, errors.New("agy conversation has no current certain binding for this seat")
	}
	return agyOwnerBinding{
		root: record.Root, seat: record.Me, target: "agy:" + record.Me,
		instance: "wake-owner", conversation: conversation, holder: parent,
	}, nil
}

func resolveLiveAgyOwner(conversation string) (agyOwnerBinding, error) {
	parent, err := launch.HolderOf(os.Getppid())
	if err != nil {
		return agyOwnerBinding{}, err
	}
	child, err := launch.HolderOf(os.Getpid())
	if err != nil {
		return agyOwnerBinding{}, err
	}
	return liveAgyIdentity.resolve(parent, child, conversation)
}

// agyPromptHook emits no opinion and exits 0 on every local path.
// Only the metadata parser runs in a goroutine, bounded by promptHookBudget.
func agyPromptHook(stdin io.Reader, stdout io.Writer, newMessageID func(time.Time) (string, error)) int {
	return agyPromptHookWithResolver(stdin, stdout, newMessageID, resolveLiveAgyOwner)
}

func agyPromptHookWithResolver(stdin io.Reader, stdout io.Writer, newMessageID func(time.Time) (string, error), resolve func(string) (agyOwnerBinding, error)) (code int) {
	defer func() {
		if recover() != nil {
			code = 0
		}
	}()
	deadline := time.Now().Add(promptHookBudget)
	type parsed struct {
		in remoteagy.PromptInput
		ok bool
	}
	read := make(chan parsed, 1)
	go func() {
		defer func() { _ = recover() }()
		in, ok := remoteagy.ParsePromptInput(stdin)
		read <- parsed{in: in, ok: ok}
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	var in remoteagy.PromptInput
	select {
	case got := <-read:
		if !got.ok {
			if os.Getenv(hookProbeEnv) == "1" {
				_, _ = fmt.Fprintf(stdout, "amq-remote %s\n", version)
			}
			return 0
		}
		in = got.in
	case <-timer.C:
		return 0
	}
	if in.Words == "" || time.Until(deadline) <= 0 {
		return 0
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		owner, err := resolve(in.ConversationID)
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "agy owner-input capture refused: %v\n", err)
			return
		}
		at := time.Now().UTC()
		eventID, err := newMessageID(at)
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "agy owner-input capture refused: cannot allocate an event ID\n")
			return
		}
		verify := func(core.PromptReport) bool {
			current, err := resolve(in.ConversationID)
			return err == nil && current == owner
		}
		capture := captureOwnerPromptForSeat(verify, owner.seat, owner.root, os.Stderr)
		left := time.Until(deadline)
		if left < 0 {
			left = 0
		}
		capture(ipc.PromptRequest{
			TargetID: owner.target, Instance: owner.instance, NativeSession: in.ConversationID,
			Harness: "agy", Mode: "interactive", WaitMS: int(left / time.Millisecond),
			Words: in.Words, EventID: eventID, ObservedAt: at.Format(time.RFC3339Nano),
			SourceBodySHA256: instruction.Digest(in.Words),
		})
	}()
	select {
	case <-done:
	case <-timer.C:
	}
	return 0
}

func agySubcommand(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) == 0 {
		say(os.Stderr, "agy subcommand required (prompt-hook | install-prompt-hook | uninstall-prompt-hook)\n")
		return protocol.ExitUsage
	}
	if args[0] != "prompt-hook" {
		if len(args) > 1 {
			fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
			fs.SetOutput(os.Stderr)
			if fs.Parse(args[1:]) == nil {
				say(os.Stderr, "%s takes no arguments\n", args[0])
			}
			return protocol.ExitUsage
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		if args[0] == "prompt-hook" {
			return 0
		}
		return 1
	}
	switch args[0] {
	case "prompt-hook":
		if agyCaptureGOOS != "darwin" {
			return 0
		}
		return agyPromptHook(stdin, stdout, format.NewMessageID)
	case "install-prompt-hook":
		if agyCaptureGOOS != "darwin" {
			say(os.Stderr, "install-prompt-hook: agy owner-input capture requires macOS\n")
			return 1
		}
		bin, err := hookExecutable()
		changed := false
		if err == nil {
			changed, err = remoteagy.InstallPromptPlugin(home, bin)
		}
		if err != nil {
			say(os.Stderr, "install-prompt-hook: %v\n", err)
			return 1
		}
		if changed {
			say(stdout, "agy owner-input plugin installed")
		} else {
			say(stdout, "agy owner-input plugin already current")
		}
		return 0
	case "uninstall-prompt-hook":
		if err := remoteagy.UninstallPromptPlugin(home); err != nil {
			say(os.Stderr, "uninstall-prompt-hook: %v\n", err)
			return 1
		}
		say(stdout, "agy owner-input plugin removed")
		return 0
	default:
		say(os.Stderr, "unknown agy subcommand %q\n", args[0])
		return protocol.ExitUsage
	}
}
