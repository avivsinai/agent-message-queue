// Package link connects a local AMQ pairing to the private transport
// companion. Neither a remote address nor an inbound request selects a root.
package link

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Root identifies a single delivery root, not a family of queues with
// interchangeable permissions. A named session stays a session.
type Root struct {
	Path  string
	ID    string
	Base  string
	Scope xferv3.WhoScope
}

func Resolve(raw string) (Root, error) {
	if strings.TrimSpace(raw) == "" {
		return Root{}, errors.New("link needs an initialized queue root")
	}
	path, err := filepath.Abs(raw)
	if err != nil {
		return Root{}, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return Root{}, Root{Path: path}.explainChange(err)
	}
	path = filepath.Join(parent, filepath.Base(path))
	// A replacement symlink hides the name recorded for the old queue.
	// Diagnose that binding before following the link to another queue.
	if info, err := os.Lstat(path); err != nil {
		return Root{}, Root{Path: path}.explainChange(err)
	} else if info.Mode()&os.ModeSymlink != 0 {
		// The courier's registry reports unreadable bindings and watches
		// for a repair, just as it does for a direct path.
		if repair := (Root{Path: path}).explainChange(nil); repair != nil {
			return Root{}, repair
		}
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return Root{}, err
		}
	}
	if err := route.ValidateSessionRoot(path); err != nil {
		return Root{}, Root{Path: path}.explainChange(fmt.Errorf("link requires an initialized queue: %w", err))
	}
	var walker route.Walker
	id, err := walker.TreeIdentityToken(path)
	if err != nil {
		return Root{}, err
	}
	// A shell hint or a child-local project file can name the child as
	// its own base. Never widen the authority of a physical session.
	base := walker.ClassifyRoot(path)
	if base == "" {
		parent := filepath.Dir(path)
		if _, err := os.Lstat(filepath.Join(parent, "agents")); err == nil {
			if err := route.ValidateSessionRoot(parent); err != nil {
				return Root{}, err
			}
			base = parent
		} else if !errors.Is(err, os.ErrNotExist) {
			return Root{}, err
		}
	}
	scope := xferv3.WhoProjectScope()
	if base == "" {
		base = path
	} else {
		base, err = filepath.EvalSymlinks(base)
		if err != nil {
			return Root{}, err
		}
		if base != filepath.Dir(path) {
			return Root{}, errors.New("link session is not a direct child of its base")
		}
		scope, err = xferv3.WhoSessionScope(filepath.Base(path))
		if err != nil {
			return Root{}, err
		}
	}
	return Root{Path: path, ID: id, Base: base, Scope: scope}, nil
}

func (r Root) VerifyRoot() error {
	actual, err := Resolve(r.Path)
	if err != nil {
		return fmt.Errorf("link root %q is unavailable: %w", r.Path, err)
	}
	if actual != r {
		return actual.explainChange(fmt.Errorf("link root or session at %q changed; verify the queue and restart amq-bridge up", r.Path))
	}
	return nil
}

// On failure consult the current map, not the old courier's snapshot.
// A replacement queue may already have valid links of its own.
func (r Root) explainChange(cause error) error {
	if !errors.Is(cause, os.ErrPermission) {
		if table, err := linkipc.ReadBindings(); err == nil {
			if repair := r.CheckBindings(table); repair != nil {
				return repair
			}
		}
	}
	return cause
}

// recorded reports whether a link names this queue: at its own path, or at
// the path that it moved from. A mount can change the device number of the
// volume, but across paths a file number alone names no queue. Two volumes
// can also swap device numbers, so a queue that is still at its recorded
// path is not this one.
func (r Root) recorded(path, id string) bool {
	if path == r.Path {
		return fsq.SamePersistedTreeIdentity(id, r.ID)
	}
	if id != r.ID {
		return false
	}
	current, err := fsq.StableTreeIdentity(path)
	return err != nil || current == r.ID || !fsq.SamePersistedTreeIdentity(id, current)
}

// CheckBindings reports every link left behind by a queue move or
// replacement. The same physical directory can move with all its peers.
func (r Root) CheckBindings(table *linkipc.Table) error {
	var problems []error
	// A queue with a link at its own path did not move there. Another link
	// can name an absent volume whose old identity this queue has now.
	bindings := table.Bindings(linkipc.Mail)
	atHome := slices.ContainsFunc(bindings, func(b linkipc.Binding) bool {
		return b.Root == r.Path && r.recorded(b.Root, b.RootID)
	})
	for _, b := range bindings {
		path := b.Root
		var cause error
		switch {
		case b.Root == r.Path && !r.recorded(b.Root, b.RootID):
			cause = fmt.Errorf("the link root at %q was replaced", b.Root)
			if r.ID == "" {
				if info, err := os.Lstat(b.Root); err != nil || info.Mode()&os.ModeSymlink == 0 {
					cause = fmt.Errorf("the link root at %q was moved, deleted or is no longer initialized", b.Root)
				}
			}
		case b.Root != r.Path && !atHome && r.recorded(b.Root, b.RootID):
			cause = fmt.Errorf("the link root moved from %q to %q", b.Root, r.Path)
			// Unlink by physical identity only if the old path is gone
			// and the same name cannot select a different local link.
			if old, err := os.Lstat(b.Root); err == nil && old.IsDir() {
				if current, err := os.Stat(r.Path); err == nil && os.SameFile(old, current) {
					return fmt.Errorf("this queue is linked as %q. Use --root %s", b.Root, hookfile.ShellQuote(b.Root))
				}
			} else if errors.Is(err, os.ErrNotExist) {
				if _, taken := table.Find(linkipc.Mail, r.Path, b.Host); !taken {
					path = r.Path
				}
			}
		default:
			continue
		}
		problems = append(problems, unlinkAt(path, b.Host, cause))
	}
	return errors.Join(problems...)
}

// ScopeName joins the local scope and the agreed public project.
// Both the project label and the optional session are single components.
// The slash cannot occur inside either of them.
func (r Root) ScopeName(project string) (string, error) {
	if !xferv3.ValidWhoLabel(project) || project == "." || project == ".." {
		return "", errors.New("link needs a public project name without path separators")
	}
	if session := r.Scope.Session(); session != "" {
		project += "/" + session
	}
	if len(project) > 128 || strings.ContainsFunc(project, func(c rune) bool { return c <= ' ' || c > '~' }) {
		return "", errors.New("link project and session must fit 128 printable ASCII characters without spaces")
	}
	return project, nil
}

func (r Root) Project(b linkipc.Binding) (string, error) {
	project, _, _ := strings.Cut(b.Scope, "/")
	expected, err := r.ScopeName(project)
	if err != nil {
		return "", err
	}
	if b.Root != r.Path || !r.recorded(b.Root, b.RootID) || b.Scope != expected {
		return "", r.unlinkError(b.Host, linkipc.ErrBindingConflict)
	}
	return project, nil
}

func (r Root) unlinkError(host string, cause error) error {
	// The replacement queue may already have a valid link. Never advise
	// its removal from a courier that still holds the old identity.
	if err := r.VerifyRoot(); err != nil {
		return err
	}
	return unlinkAt(r.Path, host, cause)
}

func unlinkAt(path, host string, cause error) error {
	// The private map accepts a wider alphabet than a bridge host.
	peer, err := xferv3.ParseHost(host)
	if err != nil {
		return err
	}
	step := ""
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		step = "move the symlink aside first, then "
	}
	return fmt.Errorf("link to %s: %w; %srun %s", host, cause, step, UnlinkCommand(path, peer))
}

// UnlinkCommand quotes the recorded path for the operator's shell.
func UnlinkCommand(path string, host xferv3.Host) string {
	return fmt.Sprintf("amq-bridge link remove --root %s --peer %s", hookfile.ShellQuote(path), host)
}

// Unlink can retire a deleted queue by its exact recorded path. Never
// follow a dangling symlink or infer another queue's physical identity.
func Unlink(ctx context.Context, raw string, host xferv3.Host) (string, error) {
	path, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	b := linkipc.Binding{Host: host.String(), Root: path}
	verify := func() error {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("cannot confirm that queue %q is still absent; check the path and retry", path)
		}
		return nil
	}
	if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
		if statErr == nil {
			// Check the recorded name before following a symlink. Its
			// target could be a different queue with the same peer.
			if err := route.ValidateSessionRoot(path); err != nil && !errors.Is(err, os.ErrPermission) {
				if table, readErr := linkipc.ReadBindings(); readErr == nil {
					if _, ok := table.Find(linkipc.Mail, path, b.Host); ok {
						return "", fmt.Errorf("%q is not an initialized queue; move the file, symlink or directory aside first, then repeat the link remove command: %w", path, err)
					}
				}
			}
		}
		root, err := Resolve(path)
		if err != nil {
			return "", err
		}
		b.Root, b.RootID, verify = root.Path, root.ID, root.VerifyRoot
	}
	var invited bool
	changed, err := edit(ctx, b, false, verify, func() ([]byte, error) {
		table, err := linkipc.ReadBindings()
		if err != nil {
			return nil, err
		}
		if peer, ok := table.Find(linkipc.Mail, b.Root, b.Host); ok {
			invited = peer.Invitation.Relay != ""
		}
		return nil, nil
	})
	if err != nil {
		return "", err
	}
	if changed {
		message := fmt.Sprintf("unlinked peer=%s services=mail,who; the bridge pairing and dial record are unchanged", host)
		if invited {
			message += ". To restore guest access, use a new invitation. Link add cannot restore it."
		}
		return message, nil
	}
	message := fmt.Sprintf("no link to %s was recorded for this queue; nothing changed", host)
	table, err := linkipc.ReadBindings()
	if err != nil {
		return "", err
	}
	var peers []string
	queue := Root{Path: b.Root, ID: b.RootID}
	for _, peer := range table.Bindings(linkipc.Mail) {
		if peer.Root == b.Root || queue.recorded(peer.Root, peer.RootID) {
			peers = append(peers, peer.Host)
		}
	}
	if len(peers) != 0 {
		message += ". Recorded peers: " + strings.Join(peers, ", ")
	}
	return message, nil
}

// Configure changes only the lookup and mail services. The lock order is
// root admission, pairing, then private map. Unlink also works after trust
// was removed and cannot delete an entry belonging to a different root.
func (r Root) Configure(ctx context.Context, host xferv3.Host, project, transportID string, enable bool) error {
	b := linkipc.Binding{Host: host.String(), Root: r.Path, RootID: r.ID, TransportID: transportID}
	if !enable {
		_, err := edit(ctx, b, false, r.VerifyRoot, nil)
		return err
	}
	if err := linkipc.CheckTransportID(transportID); err != nil {
		return err
	}
	scope, err := r.ScopeName(project)
	if err != nil {
		return err
	}
	// A replacement queue may not even have a bridge identity yet.
	// EditServices checks again under the map lock before any change.
	table, err := linkipc.ReadBindings()
	if err != nil {
		return err
	}
	if err := r.CheckBindings(table); err != nil {
		return err
	}
	local, err := bridge.LoadHostID(r.Path)
	if err != nil {
		return err
	}
	if local == host.String() {
		return errors.New("a link cannot target the local host")
	}
	if _, err := bridge.LoadIdentity(r.Path); err != nil {
		return fmt.Errorf("load local bridge identity: %w", err)
	}
	b.Scope = scope
	admission, err := zapgate.AcquireWriterLeaseContext(ctx, r.Path)
	if err != nil {
		return err
	}
	defer admission.Release()
	if err := r.VerifyRoot(); err != nil {
		return err
	}
	err = xferv3.WithPairingContext(ctx, r.Path, host, func(p xferv3.Pairing) error {
		b.Pairing = hex.EncodeToString(p.Digest[:])
		_, err := edit(ctx, b, true, r.VerifyRoot, nil)
		return err
	})
	if missingPeer(err) {
		return fmt.Errorf("pair with %s first: run amq-bridge peer add --root %s --from-line LINE --confirm-fingerprint FINGERPRINT --allow-in HANDLES: %w", host, hookfile.ShellQuote(r.Path), err)
	}
	return err
}

// A partial pairing already names its missing half and repair command.
func missingPeer(err error) bool {
	_, partial := errors.AsType[*xferv3.HalfPairingError](err)
	return errors.Is(err, xferv3.ErrNoPeer) && !partial
}

// Enroll publishes the route and binding of one approved setup. The caller
// holds writer admission and the pairing lock. After validating the binding
// under the map lock, prepare rechecks the approved plan and stores the pin.
// A nil route leaves the companion's network policy alone.
func (r Root) Enroll(ctx context.Context, b linkipc.Binding, prepare func() ([]byte, error)) error {
	if b.Root != r.Path || b.RootID != r.ID || prepare == nil {
		return errors.New("invalid link enrollment")
	}
	_, err := edit(ctx, b, true, r.VerifyRoot, prepare)
	return err
}

// PlanServices names the conflicting link and a safe removal command.
// Never suggest unlinking another live project to reuse its scope.
func PlanServices(b linkipc.Binding, enable bool) (string, []byte, error) {
	name, body, err := linkipc.EditServices(b, enable, Root{Path: b.Root, ID: b.RootID}.recorded)
	if !enable || err == nil {
		return name, body, err
	}
	if conflict, ok := errors.AsType[*linkipc.TransportIDConflict](err); ok {
		err = unlinkAt(b.Root, conflict.Host, fmt.Errorf("%w. Check both host names before replacing this link", err))
	}
	if errors.Is(err, linkipc.ErrBindingConflict) {
		err = unlinkAt(b.Root, b.Host, err)
	}
	if conflict, ok := errors.AsType[*linkipc.ScopeConflict](err); ok {
		old := conflict.Existing
		if _, statErr := os.Lstat(old.Root); errors.Is(statErr, os.ErrNotExist) {
			err = unlinkAt(old.Root, old.Host, err)
		}
	}
	return name, body, err
}

func edit(ctx context.Context, b linkipc.Binding, enable bool, verify func() error, prepare func() ([]byte, error)) (bool, error) {
	dir, err := linkipc.Dir()
	if err != nil {
		return false, err
	}
	if enable {
		if _, err := amqhome.EnsureDir(); err != nil {
			return false, err
		}
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return false, err
		}
	}
	file, err := linkipc.OpenBindingsLock()
	if !enable && errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var changed bool
	err = withBindings(ctx, file, verify, func() error {
		name, body, err := PlanServices(b, enable)
		if err != nil {
			return err
		}
		if body != nil && b.Invitation != (linkipc.Invitation{}) {
			guard, err := linkipc.OpenInvitationGuard()
			if err != nil {
				return err
			}
			defer func() { _ = guard.Close() }()
		}
		var files []fsq.StateFile
		if prepare != nil {
			routes, err := prepare()
			if err != nil {
				return err
			}
			if routes != nil {
				files = append(files, fsq.StateFile{Name: linkipc.SettingsName, Data: routes, Perm: 0600})
			}
		}
		if body != nil {
			changed = true
			files = append(files, fsq.StateFile{Name: name, Data: body, Perm: 0600})
		}
		return fsq.WriteStateFiles(dir, files)
	})
	return changed && err == nil, err
}

// RenameUnpaired serializes a reviewed name change with enrollment. The
// caller holds write admission. Recheck the approved queue, keys and lack
// of pairings under the same map lock that protects the first enrollment.
func (r Root) RenameUnpaired(ctx context.Context, host xferv3.Host, recheck func() error) error {
	if host.String() == "" || recheck == nil {
		return errors.New("invalid link host change")
	}
	file, err := linkipc.OpenBindingsLock()
	if err != nil {
		return err
	}
	return withBindings(ctx, file, r.VerifyRoot, func() error {
		if err := recheck(); err != nil {
			return err
		}
		_, err := fsq.WriteStateFile(r.Path, filepath.Join("bridge", bridge.HostIDFileName), []byte(host.String()+"\n"), 0600)
		return err
	})
}

func withBindings(ctx context.Context, file *os.File, verify, run func() error) error {
	defer func() { _ = file.Close() }()
	return lock.WithExclusiveFileLockUntilFile(file, func() bool { return ctx.Err() != nil }, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := verify(); err != nil {
			return err
		}
		return run()
	})
}
