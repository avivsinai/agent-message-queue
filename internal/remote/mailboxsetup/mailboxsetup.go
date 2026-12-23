// Package mailboxsetup contains the shared setup of an AMQ handle's owner
// mailbox binding. The machine credential is the local fact that phone setup
// exists; naming and base binding construction are the same for an explicit
// attach and a managed launch.
package mailboxsetup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/codex"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Configured reports whether this machine has a single machine-agent
// credential with a valid in-window owner grant under the same local rules
// amq-remote serve enforces. No key or a single key without a grant returns
// (false, nil); ambiguous keys, expired grants, or unreadable credentials
// return an error carrying serve's refusal reason and remedy.
func Configured() (bool, error) {
	home, err := amqhome.Dir()
	if err != nil {
		return false, fmt.Errorf("cannot read phone setup: %w", err)
	}
	check, err := machinecred.InspectLocal(home, time.Now())
	if err != nil {
		return false, fmt.Errorf("cannot read phone setup: %w", err)
	}
	switch check.State {
	case machinecred.LocalNone:
		return false, nil
	case machinecred.LocalReady:
		return true, nil
	case machinecred.LocalNoAuth:
		if errors.Is(check.Err, machinecred.ErrNoAuthority) {
			return false, nil
		}
		return false, errors.New(check.Line)
	default:
		return false, errors.New(check.Line)
	}
}

// Name is the default binding name of a mailbox session:
// <handle>-<project>-<session> for an AMQ root <project>/.agent-mail/<session>.
func Name(handle, root string) string {
	project, session := Place(root)
	return binding.SanitizeName(strings.Join([]string{handle, project, session}, "-"))
}

// NewBinding constructs the common mailbox binding. Callers add the harness
// evidence they own before writing it.
func NewBinding(root, handle string) binding.Binding {
	root = canonicalRoot(root)
	project, session := Place(root)
	machine := binding.Machine()
	return binding.Binding{
		Carrier: binding.CarrierMailbox,
		Root:    root,
		Handle:  handle,
		Display: handle,
		Name:    Name(handle, root),
		Label:   binding.SessionLabel(handle, strings.TrimSuffix(project+"/"+session, "/"), machine),
		Machine: machine,
	}
}

// EnsureBuzz registers the carrier in an existing roster. A rosterless root
// stays rosterless, matching an explicit mailbox attach.
func EnsureBuzz(root *fsq.DeliveryRoot) error {
	_, err := config.EnsureAgentIfConfiguredOn(root, "buzz")
	return err
}

// Seat is the launch-owned identity of one live mailbox participant.
type Seat struct {
	Handle         string
	Harness        string
	HarnessSession string
	Cwd            string
	ConfigDir      string
	Holder         launch.HolderIdentity
	// ReplaceExisting prevents preservation when a fresh capture has no ID yet.
	ReplaceExisting bool
}

// NewSeat builds one seat identity for every launch writer.
func NewSeat(handle, harnessKind, harnessSession, cwd string, env map[string]string) Seat {
	seat := Seat{Handle: handle, Harness: harnessKind, HarnessSession: harnessSession, Cwd: cwd}
	if harnessKind != harness.Claude {
		return seat
	}
	if dir := env["CLAUDE_CONFIG_DIR"]; filepath.IsAbs(dir) {
		seat.ConfigDir = filepath.Clean(dir)
		return seat
	}
	home, _ := os.UserHomeDir()
	if dir := harness.ClaudeConfigDir(home); filepath.IsAbs(dir) {
		seat.ConfigDir = filepath.Clean(dir)
	}
	return seat
}

// LinkResult is the outcome for one seat. State is linked, off, or unavailable.
type LinkResult struct {
	State  string
	Name   string
	Reason string
}

const (
	StateLinked      = "linked"
	StateOff         = "off"
	StateUnavailable = "unavailable"
)

// Link binds seats through an already configured machine agent. A missing
// credential returns no results and writes nothing. A seat without a proven
// live holder writes no binding and reports unavailable with the attach --self
// remedy. Failures are per-seat results so the caller's successful launch
// remains successful.
func Link(root *fsq.DeliveryRoot, seats []Seat) map[string]LinkResult {
	if root == nil || len(seats) == 0 {
		return nil
	}
	configured, err := Configured()
	if err != nil {
		return unavailableLinks(seats, err.Error())
	}
	if !configured {
		return nil
	}
	probed := probeAppServerBindings(root.Base(), seats)
	admission, err := zapgate.Admit(root.Base())
	if err != nil {
		return unavailableLinks(seats, err.Error())
	}
	defer admission.Release()

	inspect := func(o binding.Binding) (binding.State, string) {
		if o.AppServer.Thread != "" {
			if p, ok := probed[o.Name]; ok && p.binding == o && p.replaceable {
				return binding.Ended, "app-server thread proved ended or absent"
			}
			return binding.Live, "app-server thread not proved ended"
		}
		return o.Liveness()
	}

	lockDeadline := time.Now().Add(linkLockTimeout)
	var buzzChecked bool
	var buzzErr error
	out := make(map[string]LinkResult, len(seats))
	for _, seat := range seats {
		holder, err := resolveSeatHolder(root, seat)
		if err != nil {
			out[seat.Handle] = LinkResult{
				State:  StateUnavailable,
				Reason: fmt.Sprintf("cannot verify live seat process (%s); run `amq-remote attach --self` inside the seat", err),
			}
			continue
		}
		b := NewBinding(root.Base(), seat.Handle)
		b.Harness, b.HarnessSession = seat.Harness, seat.HarnessSession
		b.Cwd, b.ConfigDir = seat.Cwd, seat.ConfigDir
		b.Holder = holder
		if detached, off := detachedWithoutBinding(b); off {
			out[seat.Handle] = LinkResult{State: StateOff, Name: detached}
			continue
		}
		if !buzzChecked {
			buzzErr = EnsureBuzz(root)
			buzzChecked = true
		}
		if buzzErr != nil {
			out[seat.Handle] = LinkResult{State: StateUnavailable, Reason: buzzErr.Error()}
			continue
		}
		name, _, err := binding.WriteLaunchSession(b, b.Name, inspect, existingConversationID, seat.ReplaceExisting, lockDeadline)
		if errors.Is(err, binding.ErrDetached) {
			name = b.Name
			if current, readErr := binding.Tombstones(); readErr == nil {
				if detached, off := binding.DetachedForAutomatic(b, current); off {
					name = detached
				}
			}
			out[seat.Handle] = LinkResult{State: StateOff, Name: name}
			continue
		}
		if err != nil {
			out[seat.Handle] = LinkResult{State: StateUnavailable, Reason: err.Error()}
			continue
		}
		out[seat.Handle] = LinkResult{State: StateLinked, Name: name}
	}
	return out
}

const linkLockTimeout = 5 * time.Second

func detachedWithoutBinding(b binding.Binding) (string, bool) {
	existing, err := binding.List()
	if err != nil {
		return "", false
	}
	for _, o := range existing {
		if o.Same(b) {
			return "", false
		}
	}
	tombs, err := binding.Tombstones()
	if err != nil {
		return "", false
	}
	return binding.DetachedForAutomatic(b, tombs)
}

func resolveSeatHolder(root *fsq.DeliveryRoot, seat Seat) (launch.HolderIdentity, error) {
	if seat.Holder.PID > 0 {
		state, reason := launch.InspectHolder(seat.Holder)
		if state != launch.LeaseValid {
			return launch.HolderIdentity{}, errors.New(reason)
		}
		return seat.Holder, nil
	}
	return launch.LiveSeatHolder(root, seat.Handle)
}

type probedAppServer struct {
	binding     binding.Binding
	replaceable bool
}

func probeAppServerBindings(root string, seats []Seat) map[string]probedAppServer {
	all, err := binding.List()
	if err != nil || len(all) == 0 {
		return nil
	}
	want := make([]binding.Binding, 0, len(seats))
	for _, seat := range seats {
		want = append(want, NewBinding(root, seat.Handle))
	}
	var view *codex.View
	var probed map[string]probedAppServer
	for _, o := range all {
		if o.AppServer.Thread == "" {
			continue
		}
		if state, _ := o.Liveness(); state == binding.Live {
			continue
		}
		matched := false
		for _, w := range want {
			if o.Same(w) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if view == nil {
			view = codex.NewView(func(sock string) ([]string, error) { return codex.LoadedThreadsWithin(sock, 2*time.Second) }, codex.DaemonPID)
		}
		if probed == nil {
			probed = map[string]probedAppServer{}
		}
		state, _ := view.Liveness(o)
		probed[o.Name] = probedAppServer{
			binding:     o,
			replaceable: state == binding.Ended || view.Absent(o),
		}
	}
	return probed
}

func existingConversationID(b binding.Binding) string {
	if b.NativeSession != "" {
		return b.NativeSession
	}
	if b.HarnessSession != "" {
		return b.HarnessSession
	}
	if b.AppServer.Thread != "" {
		return b.AppServer.Thread
	}
	if b.Transcript == "" {
		return ""
	}
	if b.Harness == harness.Codex {
		if thread := codex.RolloutThread(b.Transcript); thread != "" {
			return thread
		}
	}
	return strings.TrimSuffix(filepath.Base(b.Transcript), filepath.Ext(b.Transcript))
}

func unavailableLinks(seats []Seat, reason string) map[string]LinkResult {
	out := make(map[string]LinkResult, len(seats))
	for _, seat := range seats {
		out[seat.Handle] = LinkResult{State: StateUnavailable, Reason: reason}
	}
	return out
}

func canonicalRoot(root string) string {
	root = filepath.Clean(root)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		return resolved
	}
	return root
}

// Place returns the project and AMQ session of a root
// <project>/.agent-mail/<session>. A root outside that layout has no session,
// and its base name is the project.
func Place(root string) (project, session string) {
	for dir := filepath.Clean(root); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == ".agent-mail" {
			return filepath.Base(filepath.Dir(dir)), session
		}
		session = filepath.Base(dir)
	}
	return filepath.Base(root), ""
}
