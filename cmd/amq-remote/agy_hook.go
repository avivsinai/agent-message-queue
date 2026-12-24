package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	remoteagy "github.com/avivsinai/agent-message-queue/internal/remote/agy"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
)

// agySeat is the AMQ seat that coop exec recorded for a running agy process.
type agySeat struct {
	record harnessidentity.ExecRecord
	root   string // canonical
	// relayed means coop exec stays above agy, so agy is not the wake owner.
	relayed bool
}

type agyOwnerBinding struct {
	root, seat, target, instance, conversation string
	holder                                     launch.HolderIdentity
}

type agyIdentityResolver struct {
	processes      func() (parent, child launch.HolderIdentity, err error)
	ancestors      func() []launch.HolderIdentity
	lookupProcess  func(launch.HolderIdentity) (harnessidentity.ExecEntry, bool, error)
	currentBinding func(string, string, string, string) (harnessidentity.AgyBindingRecord, bool, error)
	readOwner      func(string, string) (launch.HolderIdentity, bool)
	inspectHolder  func(launch.HolderIdentity) (launch.LeaseState, string)
	directChild    func(launch.HolderIdentity, launch.HolderIdentity) bool
	relayMode      func() bool
}

var liveAgyIdentity = agyIdentityResolver{
	processes: func() (parent, child launch.HolderIdentity, err error) {
		if parent, err = launch.HolderOf(os.Getppid()); err == nil {
			child, err = launch.HolderOf(os.Getpid())
		}
		return parent, child, err
	},
	ancestors:      launch.Ancestors,
	lookupProcess:  harnessidentity.LookupProcess,
	currentBinding: harnessidentity.CurrentBinding,
	readOwner:      wakelock.ReadOwner,
	inspectHolder:  launch.InspectHolder,
	directChild:    launch.DirectChild,
	relayMode:      func() bool { return os.Getenv("AGY_CLI_OSC7501") == "on" },
}

// agyRelayAncestor is the position of coop exec among the hook's ancestors
// when it relays agy's terminal: agy, the relay helper, coop exec.
const agyRelayAncestor = 2

const (
	agyTargetPrefix = "agy:"
	agyInstance     = "wake-owner"
)

func canonicalAgyRoot(root string) string {
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(root)
}

func sameAgyProcess(a, b launch.HolderIdentity) bool {
	return a.PID > 0 && a.PID == b.PID && a.ProcessStart != "" && a.ProcessStart == b.ProcessStart && launch.CompareBootID(a.BootID, b.BootID) == launch.BootIDMatch
}

// seat names the AMQ seat of the agy process that runs the hook. It only
// selects the seat whose capture settings apply; bind proves the prompt.
func (r agyIdentityResolver) seat(parent launch.HolderIdentity) (agySeat, bool) {
	if record, ok := r.agyRecord(parent); ok {
		return agySeat{record: record, root: canonicalAgyRoot(record.Root)}, true
	}
	if !r.relayMode() {
		return agySeat{}, false
	}
	chain := r.ancestors()
	if len(chain) <= agyRelayAncestor {
		return agySeat{}, false
	}
	record, ok := r.agyRecord(chain[agyRelayAncestor])
	if !ok {
		return agySeat{}, false
	}
	return agySeat{record: record, root: canonicalAgyRoot(record.Root), relayed: true}, true
}

func (r agyIdentityResolver) agyRecord(holder launch.HolderIdentity) (harnessidentity.ExecRecord, bool) {
	entry, current, err := r.lookupProcess(holder)
	return entry.Record, err == nil && current && entry.Record.Harness == "agy"
}

// bind proves that the prompt came from the seat's live agy process and from
// the conversation that AMQ recorded for the seat.
func (r agyIdentityResolver) bind(seat agySeat, parent, child launch.HolderIdentity, conversation string) (agyOwnerBinding, error) {
	if seat.relayed {
		return agyOwnerBinding{}, errors.New("agy OSC relay mode is unsupported for owner capture; unset AGY_CLI_OSC7501 or use a direct launch")
	}
	if state, _ := r.inspectHolder(parent); state != launch.LeaseValid || !r.directChild(parent, child) {
		return agyOwnerBinding{}, errors.New("agy prompt parent is not the live direct parent")
	}
	record := seat.record
	owner, ok := r.readOwner(seat.root, record.Me)
	if !ok || !sameAgyProcess(owner, parent) {
		return agyOwnerBinding{}, errors.New("agy prompt parent is not the seat's live wake owner")
	}
	binding, current, err := r.currentBinding(seat.root, record.RootID, record.Me, conversation)
	if err != nil {
		return agyOwnerBinding{}, fmt.Errorf("the seat's agy conversation record cannot be read: %w", err)
	}
	if !current || canonicalAgyRoot(binding.Root) != seat.root || canonicalAgyRoot(binding.BaseRoot) != canonicalAgyRoot(record.BaseRoot) || binding.Me != record.Me {
		return agyOwnerBinding{}, errors.New("AMQ has not recorded this conversation as the seat's current one; an amq command that agy runs with write access to ~/.amq records it")
	}
	return agyOwnerBinding{
		root: seat.root, seat: record.Me, target: agyTargetPrefix + record.Me,
		instance: agyInstance, conversation: conversation, holder: parent,
	}, nil
}

// agyPromptHook emits no opinion and exits 0 on every local path.
func agyPromptHook(stdin io.Reader, stdout io.Writer, newMessageID func(time.Time) (string, error)) int {
	return runAgyPromptHook(stdin, stdout, os.Stderr, newMessageID, liveAgyIdentity)
}

const agyOutcomeUnknown = "agy owner-input capture outcome unknown"

type agyHookOutcome struct {
	probe  bool
	reason string // one line, without the prompt
}

// runAgyPromptHook bounds the whole attempt by promptHookBudget. agy loads the
// plugin for every session of the user, so the hook writes nothing until it
// has found a seat with enabled agy capture. For such a seat it writes one
// reason line when the owner's words are not saved.
func runAgyPromptHook(stdin io.Reader, stdout, stderr io.Writer, newMessageID func(time.Time) (string, error), r agyIdentityResolver) int {
	deadline := time.Now().Add(promptHookBudget)
	var enabled atomic.Bool
	done := make(chan agyHookOutcome, 1)
	go func() {
		out := agyHookOutcome{reason: agyOutcomeUnknown}
		defer func() {
			_ = recover()
			done <- out
		}()
		out = captureAgyPrompt(stdin, deadline, newMessageID, r, &enabled)
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	out := agyHookOutcome{reason: agyOutcomeUnknown}
	select {
	case out = <-done:
	case <-timer.C:
	}
	if out.probe {
		_, _ = fmt.Fprintf(stdout, "amq-remote %s\n", version)
	} else if out.reason != "" && enabled.Load() {
		_, _ = fmt.Fprintln(stderr, out.reason)
	}
	return 0
}

func captureAgyPrompt(stdin io.Reader, deadline time.Time, newMessageID func(time.Time) (string, error), r agyIdentityResolver, enabled *atomic.Bool) agyHookOutcome {
	refused := func(reason any) agyHookOutcome {
		return agyHookOutcome{reason: fmt.Sprintf("agy owner-input capture refused: %v", reason)}
	}
	var seat agySeat
	found := false
	parent, child, err := r.processes()
	if err == nil {
		seat, found = r.seat(parent)
	}
	var cfg instruction.CaptureConfig
	var settingsErr error
	if found {
		cfg, settingsErr = readSeatCaptureConfig(seat.root, seat.record.Me)
		// Settings that cannot be read may be enabled, so they get a reason.
		enabled.Store(settingsErr != nil || (cfg.Enabled && cfg.Harness == "agy"))
	}
	in, readable := remoteagy.ParsePromptInput(stdin)
	switch {
	case !readable && os.Getenv(hookProbeEnv) == "1":
		return agyHookOutcome{probe: true}
	case !enabled.Load():
		return agyHookOutcome{}
	case settingsErr != nil:
		return refused(fmt.Errorf("the seat's queue root or capture settings cannot be read: %w", settingsErr))
	case !readable:
		return refused("payload cannot be read")
	case in.Words == "":
		return agyHookOutcome{}
	case time.Until(deadline) <= 0:
		return agyHookOutcome{reason: agyOutcomeUnknown}
	}
	at := time.Now().UTC()
	eventID, err := newMessageID(at)
	if err != nil {
		return refused("cannot allocate an event ID")
	}
	req := ipc.PromptRequest{
		TargetID: agyTargetPrefix + seat.record.Me, Instance: agyInstance, NativeSession: in.ConversationID,
		Harness: "agy", Mode: "interactive", Words: in.Words, EventID: eventID,
		ObservedAt: at.Format(time.RFC3339Nano), SourceBodySHA256: instruction.Digest(in.Words),
	}
	if err := captureBindingMismatch(cfg, req); err != nil {
		return refused(err)
	}
	owner, err := r.bind(seat, parent, child, in.ConversationID)
	if err != nil {
		return refused(err)
	}
	verify := func(core.PromptReport) bool {
		again, ok := r.seat(parent)
		if !ok {
			return false
		}
		current, err := r.bind(again, parent, child, in.ConversationID)
		return err == nil && current == owner
	}
	var output bytes.Buffer
	req.WaitMS = int(max(0, time.Until(deadline)) / time.Millisecond)
	if captureOwnerPromptForSeat(verify, owner.seat, owner.root, &output)(req).CaptureStatus == "saved" {
		return agyHookOutcome{}
	}
	// AMQ's own doorbell and relayed lines are not owner words; the capture
	// path skips them without a line.
	line, _, _ := strings.Cut(output.String(), "\n")
	return agyHookOutcome{reason: line}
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
		if runtime.GOOS != "darwin" {
			return 0
		}
		return agyPromptHook(stdin, stdout, format.NewMessageID)
	case "install-prompt-hook":
		if runtime.GOOS != "darwin" {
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
