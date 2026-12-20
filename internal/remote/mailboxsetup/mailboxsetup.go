// Package mailboxsetup contains the shared setup of an AMQ handle's owner
// mailbox binding. The machine credential is the local fact that phone setup
// exists; naming and base binding construction are the same for an explicit
// attach and a managed launch.
package mailboxsetup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Configured reports whether this machine has the enrolled machine-agent
// credential that serves owner channels. It only reads the credential root.
func Configured() (bool, error) {
	home, err := amqhome.Dir()
	if err != nil {
		return false, err
	}
	agents, err := machinecred.Agents(home)
	return len(agents) > 0, err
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
// credential returns no results and writes nothing. Failures are per-seat
// results so the caller's successful launch remains successful.
func Link(root *fsq.DeliveryRoot, seats []Seat) map[string]LinkResult {
	if root == nil || len(seats) == 0 {
		return nil
	}
	configured, err := Configured()
	if err != nil {
		return unavailableLinks(seats, "cannot read phone setup: "+err.Error())
	}
	if !configured {
		return nil
	}
	admission, err := zapgate.Admit(root.Base())
	if err != nil {
		return unavailableLinks(seats, err.Error())
	}
	defer admission.Release()
	bound, err := binding.List()
	if err != nil {
		return unavailableLinks(seats, "cannot read phone bindings: "+err.Error())
	}
	tombs, err := binding.Tombstones()
	if err != nil {
		return unavailableLinks(seats, "cannot read phone bindings: "+err.Error())
	}
	out := make(map[string]LinkResult, len(seats))
	bindings := make(map[string]binding.Binding, len(seats))
	needsRoster := false
	for _, seat := range seats {
		b := NewBinding(root.Base(), seat.Handle)
		b.Harness, b.HarnessSession = seat.Harness, seat.HarnessSession
		b.Cwd, b.ConfigDir = seat.Cwd, seat.ConfigDir
		live := false
		for _, existing := range bound {
			if existing.Same(b) && !seat.ReplaceExisting && binding.SameHarnessConversation(existing, b) {
				out[seat.Handle] = LinkResult{State: StateLinked, Name: existing.Name}
				live, needsRoster = true, true
				break
			}
		}
		if live {
			continue
		}
		if name, off := binding.DetachedForAutomatic(b, tombs); off {
			out[seat.Handle] = LinkResult{State: StateOff, Name: name}
			continue
		}
		bindings[seat.Handle] = b
		needsRoster = true
	}
	if needsRoster {
		if err := EnsureBuzz(root); err != nil {
			for _, seat := range seats {
				if out[seat.Handle].State != StateOff {
					out[seat.Handle] = LinkResult{State: StateUnavailable, Reason: err.Error()}
				}
			}
			return out
		}
	}
	for _, seat := range seats {
		b, ok := bindings[seat.Handle]
		if !ok {
			continue
		}
		write := binding.WriteSessionUnlessDetached
		if seat.ReplaceExisting {
			write = binding.WriteSessionReplacingUnlessDetached
		}
		name, _, err := write(b, b.Name, binding.Binding.Liveness)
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
		if err == nil {
			_, err = binding.Retire(binding.RemovedMoved, func(old binding.Binding) bool {
				return old.Same(b) && old.Name != name
			})
		}
		if err != nil {
			out[seat.Handle] = LinkResult{State: StateUnavailable, Reason: err.Error()}
			continue
		}
		out[seat.Handle] = LinkResult{State: StateLinked, Name: name}
	}
	return out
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
