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
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return Root{}, err
	}
	if err := route.ValidateSessionRoot(path); err != nil {
		return Root{}, fmt.Errorf("link requires an initialized queue: %w", err)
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
		return err
	}
	if actual != r {
		return fmt.Errorf("link root or session at %q changed; verify the queue and restart amq-bridge up", r.Path)
	}
	return nil
}

// Both the project label and the optional session are single components.
// The slash cannot occur inside either of them.
func (r Root) scopeName(project string) (string, error) {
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
	expected, err := r.scopeName(project)
	if err != nil {
		return "", err
	}
	if b.Root != r.Path || b.RootID != r.ID || b.Scope != expected {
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
	// The private map accepts a wider alphabet than a bridge host.
	// Only render a command for a host the operator can actually unlink.
	if _, err := xferv3.ParseHost(host); err != nil {
		return err
	}
	return unlinkAt(r.Path, host, cause)
}

func unlinkAt(path, host string, cause error) error {
	return fmt.Errorf("link to %s: %w; run amq-bridge dial unlink --root %s --peer %s", host, cause, hookfile.ShellQuote(path), host)
}

// Unlink can retire a deleted queue by its exact recorded path. Never
// follow a dangling symlink or infer another queue's physical identity.
func Unlink(ctx context.Context, path string, host xferv3.Host) error {
	missing := func() bool {
		_, err := os.Lstat(path)
		return errors.Is(err, os.ErrNotExist)
	}
	if filepath.IsAbs(path) && filepath.Clean(path) == path && missing() {
		b := linkipc.Binding{Host: host.String(), Root: path}
		return edit(ctx, b, false, func() error {
			if !missing() {
				return fmt.Errorf("cannot confirm that queue %q is still absent; check the path and retry", path)
			}
			return nil
		})
	}
	root, err := Resolve(path)
	if err != nil {
		return err
	}
	return root.Configure(ctx, host, "", "", false)
}

// Configure changes only the lookup and mail services. The lock order is
// root admission, pairing, then private map. Unlink also works after trust
// was removed and cannot delete an entry belonging to a different root.
func (r Root) Configure(ctx context.Context, host xferv3.Host, project, peer string, enable bool) error {
	b := linkipc.Binding{Host: host.String(), Root: r.Path, RootID: r.ID, Peer: peer}
	if !enable {
		return edit(ctx, b, false, r.VerifyRoot)
	}
	if err := linkipc.CheckPeerID(peer); err != nil {
		return err
	}
	scope, err := r.scopeName(project)
	if err != nil {
		return err
	}
	// A replacement queue may not even have a bridge identity yet.
	// EditServices checks again under the map lock before any change.
	reg, err := linkipc.OpenRegistry(nil)
	if err != nil {
		return err
	}
	if old, ok := reg.Table().Find(linkipc.Mail, b.Host); ok && old.RootID != r.ID {
		if old.Root != r.Path {
			return unlinkAt(old.Root, b.Host, fmt.Errorf("already linked in queue %q", old.Root))
		}
		return r.unlinkError(b.Host, linkipc.ErrBindingConflict)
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
		return edit(ctx, b, true, r.VerifyRoot)
	})
	if missingPeer(err) {
		return fmt.Errorf("pair with %s first: run amq-bridge peer add --root %s --from-line LINE --confirm-fingerprint FINGERPRINT --allow-in HANDLES: %w", host, hookfile.ShellQuote(r.Path), err)
	}
	if errors.Is(err, linkipc.ErrBindingConflict) {
		return r.unlinkError(b.Host, err)
	}
	return err
}

// A partial pairing already names its missing half and repair command.
func missingPeer(err error) bool {
	_, partial := errors.AsType[*xferv3.HalfPairingError](err)
	return errors.Is(err, xferv3.ErrNoPeer) && !partial
}

func edit(ctx context.Context, b linkipc.Binding, enable bool, verify func() error) error {
	dir, err := linkipc.Dir()
	if err != nil {
		return err
	}
	if enable {
		if _, err := amqhome.EnsureDir(); err != nil {
			return err
		}
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	file, err := linkipc.OpenBindingsLock()
	if !enable && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	return lock.WithExclusiveFileLockUntilFile(file, func() bool { return ctx.Err() != nil }, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := verify(); err != nil {
			return err
		}
		name, body, err := linkipc.EditServices(b, enable)
		if err != nil || body == nil {
			return err
		}
		_, err = fsq.WriteStateFile(dir, name, body, 0600)
		return err
	})
}
