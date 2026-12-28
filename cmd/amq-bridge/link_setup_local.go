package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/inventory"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Only the public identity comes back from amq-link. Neither helper gets
// terminal input or any value from the remote offer.
func setupCommand(name string, args ...string) (string, error) {
	exe, err := link.SetupProgram(name, version)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = append(os.Environ(), "AMQ_NO_UPDATE_CHECK=1")
	cmd.WaitDelay = time.Second
	var output, diagnostic boundedOutput
	cmd.Stdout, cmd.Stderr = &output, &diagnostic
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		detail := strings.Map(func(r rune) rune {
			if !unicode.IsPrint(r) {
				return ' '
			}
			return r
		}, diagnostic.buf.String())
		if detail = strings.TrimSpace(detail); detail != "" {
			return "", fmt.Errorf("%s %s failed: %w: %s", name, args[0], err, detail)
		}
		return "", fmt.Errorf("%s %s failed: %w; check the local installation and permissions, then rerun setup", name, args[0], err)
	}
	return strings.TrimSpace(output.buf.String()), nil
}

// The bridge can notice replacement during a lock wait without reading
// the transport secret or starting a helper inside the critical section.
type transportStamp struct {
	id       string
	modified time.Time
	size     int64
}

func inspectTransport() (transportStamp, error) {
	dir, err := linkipc.Dir()
	if err != nil {
		return transportStamp{}, err
	}
	path := filepath.Join(dir, linkipc.IdentityName)
	info, err := os.Lstat(path)
	if err != nil {
		return transportStamp{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return transportStamp{}, errors.New("expected a private transport identity file with mode 0600")
	}
	id, err := fsq.StableFileIdentity(path)
	return transportStamp{id, info.ModTime(), info.Size()}, err
}

// Capture only facts that affect the operator's decision. Activity times
// and liveness may change while the operators compare their displays.
type setupState struct {
	stamp               transportStamp
	root                link.Root
	fresh               bool
	unpaired, needsAck  bool
	owedPeer            xferv3.Host
	owedID              xferv3.ID
	anchor              string
	host, line          string
	visible, recipients string
	project, routes     string
}

type setupLocal struct {
	setupState
	transport string
}

func (l setupState) discardAdvice() string {
	return fmt.Sprintf("Only if you accept losing this message, run amq-bridge discard --root %s --peer %s --id %s", shellQuoteDialArg(l.root.Path), l.owedPeer, l.owedID)
}

// Both a pairing and a queued transfer bind the public host name.
func (l setupLocal) canNameHost() bool {
	return l.host == "" || l.unpaired && l.owedPeer.String() == "" && l.line != "" && l.transport != ""
}

// Rebuild a renamed offer from the approved public values. Reading new
// keys from disk here could accept a replacement during preparation.
func (l setupLocal) lineForHost(host xferv3.Host) (string, error) {
	if l.line == "" || host.String() == l.host {
		return l.line, nil
	}
	if !l.canNameHost() {
		return "", errSetupChanged
	}
	old, err := xferv3.ParseLine(l.line)
	if err != nil {
		return "", err
	}
	_, generation, public, err := bridge.ParsePublicIdentity([]byte(old.Record))
	if err != nil {
		return "", err
	}
	return xferv3.FormatLine(host, bridge.PublicRecord(host.String(), generation, public), "", old.X25519)
}

func setupPath(raw string) (string, error) {
	if raw == "" || strings.ContainsFunc(raw, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", errors.New("enter a local queue directory")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		raw = filepath.Join(home, raw[1:])
	}
	full, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	if full == filepath.Clean(home) {
		return "", errors.New("the home directory cannot be a queue; choose a dedicated directory")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(full))
	if err != nil {
		return "", fmt.Errorf("choose a queue in an existing directory: %w", err)
	}
	return filepath.Join(parent, filepath.Base(full)), nil
}

func checkSetupDirs(root string) error {
	for _, rel := range []string{".", "meta", "agents", "bridge", "bridge/trusted", "bridge/peers", "bridge/pairing", "bridge/tx"} {
		path := filepath.Join(root, rel)
		st, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return fmt.Errorf("setup needs a plain directory at %q", path)
		}
	}
	return nil
}

func inspectSetup(path string) (setupLocal, error) {
	var l setupLocal
	if err := linkipc.CheckServicePaths(); err != nil {
		return l, err
	}
	if err := ownerproof.GuardWrite(path, thread.HumanHandle); err != nil {
		return l, err
	}
	state, err := inspectSetupState(path)
	if err != nil {
		return l, err
	}
	l.setupState = state
	if l.fresh {
		if _, err := link.SetupProgram("amq", version); err != nil {
			return l, err
		}
	}
	if l.stamp.id == "" {
		_, err = link.SetupProgram("amq-link", version)
		return l, err
	}
	l.transport, err = setupCommand("amq-link", "identity")
	if err != nil {
		return l, err
	}
	return l, linkipc.CheckTransportID(l.transport)
}

// inspectSetupState performs only local reads. It can revalidate a plan
// after waiting for the pairing and binding locks without running a child.
func inspectSetupState(path string) (setupState, error) {
	var l setupState
	if err := checkSetupDirs(path); err != nil {
		return l, err
	}
	entries, readErr := os.ReadDir(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return l, readErr
	}
	var err error
	l.unpaired, l.needsAck, err = xferv3.CheckPairingLedger(path)
	if errors.Is(err, xferv3.ErrEmptyLedger) {
		return l, fmt.Errorf("the transfer record of an existing pairing is missing; restore the ledger or run amq-bridge up --root %s --link --acknowledge-empty-ledger only if you accept that an old message can arrive a second time", shellQuoteDialArg(path))
	}
	if err != nil {
		return l, err
	}
	l.fresh = len(entries) == 0
	if l.fresh {
		// An empty queue may not exist yet. Bind the approval to the
		// existing directory, or to its parent when creating the leaf.
		parent := filepath.Dir(path)
		anchor := path
		if errors.Is(readErr, os.ErrNotExist) {
			anchor = parent
		}
		var walker route.Walker
		l.anchor, err = walker.TreeIdentityToken(anchor)
		if err != nil {
			return l, err
		}
		l.root = link.Root{Path: path, Base: path, Scope: xferv3.WhoProjectScope()}
		if _, err := os.Lstat(filepath.Join(parent, "agents")); err == nil {
			if err := route.ValidateSessionRoot(parent); err != nil {
				return l, err
			}
			l.root.Base = parent
			l.root.Scope, err = xferv3.WhoSessionScope(filepath.Base(path))
			if err != nil {
				return l, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return l, err
		}
	} else {
		l.root, err = link.Resolve(path)
		if err != nil {
			return l, fmt.Errorf("choose an empty directory or repair the queue with amq init: %w", err)
		}
		if err := l.listAgents(); err != nil {
			return l, err
		}
		_, err = os.Lstat(bridge.IdentityPath(path))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return l, err
		}
		hasIdentity := err == nil
		l.host, err = bridge.LoadHostID(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return l, err
		}
		if hasIdentity && l.host != "" {
			_, _, _, line, err := localPairingLine(path)
			if err != nil {
				return l, err
			}
			l.line, err = xferv3.FormatLine(line.Host, line.Record, "", line.X25519)
			if err != nil {
				return l, err
			}
		}
		if l.unpaired || l.line == "" {
			l.owedPeer, l.owedID, err = xferv3.FirstPendingTransfer(path)
			if err != nil {
				return l, fmt.Errorf("check outgoing mail before setup: %w", err)
			}
			if l.owedPeer.String() != "" {
				if !hasIdentity {
					return l, fmt.Errorf("mail to %s was signed with the lost bridge key. Restore the original bridge identity. %s", l.owedPeer, l.discardAdvice())
				}
				if l.host == "" {
					return l, fmt.Errorf("mail to %s is waiting. Restore the original bridge/host-id before setup. %s", l.owedPeer, l.discardAdvice())
				}
			}
		}
		if hasIdentity && l.host == "" {
			return l, fmt.Errorf("bridge/host-id is missing. Restore the original host name from backup in %s with mode 0600, then run amq-bridge link setup again", shellQuoteDialArg(bridge.HostIDPath(path)))
		}
	}
	table, err := linkipc.ReadBindings()
	if err != nil {
		return l, err
	}
	if !l.fresh {
		if err := l.root.CheckBindings(table); err != nil {
			return l, err
		}
	}
	for _, service := range linkipc.Services() {
		for _, b := range table.Bindings(service) {
			if b.Root != path {
				continue
			}
			if l.line == "" || l.unpaired {
				host, err := xferv3.ParseHost(b.Host)
				if err != nil {
					return l, err
				}
				unlink := link.UnlinkCommand(path, host)
				if l.line == "" {
					if l.fresh && readErr == nil {
						return l, fmt.Errorf("this linked queue lost its bridge identity; restore the queue or move the empty directory aside, then run %s", unlink)
					}
					return l, fmt.Errorf("this linked queue lost its bridge identity; restore it or start over with %s", unlink)
				}
				return l, fmt.Errorf("binding for %s has no pairing; restore the pairing or run %s before setup", host, unlink)
			}
			if service != linkipc.Mail {
				continue
			}
			project, err := l.root.Project(b)
			if err != nil {
				return l, err
			}
			if l.project == "" {
				l.project = project
			}
		}
	}
	l.stamp, err = inspectTransport()
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return l, err
		}
		if len(table.TransportIDs()) > 0 {
			return l, errors.New("a bound transport key is missing; restore it before pairing")
		}
	}
	data, err := linkipc.ReadPrivate(linkipc.SettingsName, linkipc.MaxSettings)
	if err != nil {
		return l, err
	}
	l.routes = string(data)
	if data != nil && len(data) == 0 {
		return l, errors.New("link.json is empty; repair the route before pairing")
	}
	return l, nil
}

func (l *setupState) listAgents() error {
	local := inventory.Local{Base: l.root.Base, Binding: xferv3.WhoBinding{Scope: l.root.Scope}}
	card, err := local.Card(time.Now())
	if err != nil {
		return err
	}
	var visible, recipients []string
	for _, a := range card.Agents {
		name := a.Handle
		if a.Session != "" {
			name = a.Session + "/" + a.Handle
		}
		visible = append(visible, name)
		if a.Session == l.root.Scope.Session() && len(inventory.MailboxIssues(l.root.Path, a.Handle)) == 0 {
			recipients = append(recipients, a.Handle)
		}
	}
	slices.Sort(visible)
	slices.Sort(recipients)
	l.visible = strings.Join(visible, ",")
	l.recipients = strings.Join(recipients, ",")
	return nil
}

var errSetupChanged = errors.New("setup inputs changed; check the local settings and run setup again")

func (c setupChoices) recheck(l setupState) error {
	if r := c.routes.Relay; r != nil {
		_, raw, err := r.Roots()
		if err != nil {
			return err
		}
		if string(raw) != c.ca {
			return errSetupChanged
		}
	}
	now, err := inspectSetupState(l.root.Path)
	if err != nil {
		return err
	}
	if l != now {
		return errSetupChanged
	}
	return nil
}

func (c setupChoices) prepare(l setupLocal) (setupLocal, error) {
	host, allow := c.host, c.allow
	if err := c.recheck(l.setupState); err != nil {
		return l, err
	}
	expected := l.line
	path := l.root.Path
	if l.fresh {
		if _, err := setupCommand("amq", "init", "--root", path, "--agents", allow); err != nil {
			return l, err
		}
	}
	root, err := link.Resolve(path)
	if err != nil {
		return l, err
	}
	if root.Path != path || root.Base != l.root.Base || root.Scope != l.root.Scope || (!l.fresh && root != l.root) {
		return l, errSetupChanged
	}
	if l.host != host || l.line == "" {
		admission, err := zapgate.Admit(path)
		if err != nil {
			return l, err
		}
		defer admission.Release()
		if err := root.VerifyRoot(); err != nil {
			return l, err
		}
		if l.host == "" {
			if err := bridge.WriteHostID(path, host); err != nil {
				return l, err
			}
		} else if l.host != host {
			next, err := xferv3.ParseHost(host)
			if err != nil {
				return l, err
			}
			expected, err = l.lineForHost(next)
			if err != nil {
				return l, err
			}
			ctx, cancel := context.WithTimeout(context.Background(), link.Opening)
			defer cancel()
			if err := root.RenameUnpaired(ctx, next, func() error { return c.recheck(l.setupState) }); err != nil {
				return l, err
			}
		}
		if l.line == "" {
			if _, err := createBridgeIdentity(path, defaultKeyGeneration); err != nil {
				return l, err
			}
		}
	}
	if l.transport == "" {
		if _, err := setupCommand("amq-link", "identity", "--new"); err != nil {
			return l, err
		}
	}
	ready, err := inspectSetup(path)
	if err != nil {
		return l, err
	}
	if ready.fresh || ready.root != root || ready.host != host || ready.line == "" || ready.transport == "" || ready.routes != l.routes || (expected != "" && ready.line != expected) || (l.transport != "" && ready.transport != l.transport) {
		return l, errSetupChanged
	}
	return ready, nil
}
