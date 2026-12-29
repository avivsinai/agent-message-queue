package link

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const Opening = 5 * time.Second

// Provider serves the root chosen by the local operator. Service sockets
// and the outbound scheduler never accept a root from the other host.
type Provider struct {
	Root
	Host     xferv3.Host
	registry *linkipc.Registry
}

func New(root string, warn func(error)) (*Provider, error) {
	reg, err := linkipc.OpenRegistry("", warn)
	if err != nil {
		return nil, fmt.Errorf("read link bindings: %w", err)
	}
	return newProvider(root, reg)
}

// NewCourier pins the local root even when there are no usable links.
// Its first scan and all later scans use the same reload rules.
func NewCourier(root string, warn func(error)) (*Provider, error) {
	return newProvider(root, linkipc.NewRegistry(warn))
}

func newProvider(root string, reg *linkipc.Registry) (*Provider, error) {
	r, err := Resolve(root)
	if err != nil {
		return nil, err
	}
	// A replacement can lack even the host key. Diagnose stale links
	// before looking for any bridge files in the new directory.
	if table, readErr := reg.Snapshot(); readErr == nil {
		if err := r.CheckBindings(table); err != nil {
			return nil, err
		}
	}
	name, err := bridge.LoadHostID(r.Path)
	if err != nil {
		return nil, fmt.Errorf("load the local bridge host: %w", err)
	}
	host, err := xferv3.ParseHost(name)
	if err != nil {
		return nil, err
	}
	return &Provider{Root: r, Host: host, registry: reg}, nil
}

func (p *Provider) Bindings(service linkipc.Service) []linkipc.Binding {
	bindings, _ := p.ScanBindings(service)
	return bindings
}

// ScanBindings returns the effective map and any problem already reported
// by the registry. A refused edit is distinct from an empty configuration.
func (p *Provider) ScanBindings(service linkipc.Service) ([]linkipc.Binding, error) {
	table, err := p.registry.Snapshot()
	return slices.DeleteFunc(table.Bindings(service), func(b linkipc.Binding) bool { return b.Root != p.Path }), err
}

// Binding looks up a host by its local name. Absence is distinct from a
// malformed or stale binding, so the scheduler can explain a refusal.
func (p *Provider) Binding(service linkipc.Service, host string) (linkipc.Binding, error) {
	table, err := p.registry.Snapshot()
	b, ok := table.Find(service, p.Path, host)
	if !ok {
		if err != nil {
			return linkipc.Binding{}, err
		}
		return linkipc.Binding{}, bridge.ErrDialNotConfigured
	}
	if _, err := p.Project(b); err != nil {
		return linkipc.Binding{}, err
	}
	return b, nil
}

// RefreshBindings records the present identity of this queue in its own
// links after a mount gave the volume another device number. The companion
// finds the service sockets by the recorded identity.
func (p *Provider) RefreshBindings(ctx context.Context) error {
	table := p.registry.Table()
	stale := func(b linkipc.Binding) bool {
		return b.Root == p.Path && b.RootID != p.ID && p.recorded(b.Root, b.RootID)
	}
	if !slices.ContainsFunc(linkipc.Services(), func(service linkipc.Service) bool {
		return slices.ContainsFunc(table.Bindings(service), stale)
	}) {
		return nil
	}
	dir, err := linkipc.Dir()
	if err != nil {
		return err
	}
	file, err := linkipc.OpenBindingsLock()
	if err != nil {
		return err
	}
	return withBindings(ctx, file, p.VerifyRoot, func() error {
		name, body, err := linkipc.RefreshRootID(p.Path, p.ID, p.recorded)
		if err != nil || body == nil {
			return err
		}
		return fsq.WriteStateFiles(dir, []fsq.StateFile{{Name: name, Data: body, Perm: 0600}})
	})
}

func (p *Provider) withPair(ctx context.Context, b linkipc.Binding, fn func(xferv3.Pairing) error) error {
	host, err := xferv3.ParseHost(b.Host)
	if err != nil {
		return err
	}
	if host == p.Host {
		return errors.New("a link cannot target the local host")
	}
	err = xferv3.WithPinnedPairing(ctx, p.Path, host, func(pair xferv3.Pairing) error {
		if b.Pairing != hex.EncodeToString(pair.Digest[:]) {
			return p.unlinkError(b.Host, errors.New("pairing changed; verify both identities before linking again"))
		}
		return fn(pair)
	})
	if missingPeer(err) {
		return p.unlinkError(b.Host, err)
	}
	return err
}

// Current runs fn with the authorized pair under its read lock. It may
// register an exchange or commit a local cache entry, never wait on a peer.
func (p *Provider) Current(ctx context.Context, b linkipc.Binding, fn func(xferv3.Pairing) error) error {
	return p.withPair(ctx, b, func(pair xferv3.Pairing) error {
		if err := p.VerifyRoot(); err != nil {
			return err
		}
		current, err := p.Binding(b.Service, b.Host)
		if err != nil {
			return err
		}
		if current != b {
			return linkipc.ErrRevoked
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return fn(pair)
	})
}

// Check validates one entry of a scheduler snapshot without reloading the
// entire map per peer. Only Current can admit a stream or a cache write.
func (p *Provider) Check(ctx context.Context, b linkipc.Binding) error {
	if _, err := p.Project(b); err != nil {
		return err
	}
	return p.withPair(ctx, b, func(xferv3.Pairing) error { return nil })
}

func (p *Provider) LocalWho(project string) (xferv3.WhoBinding, error) {
	key, err := bridge.LoadIdentity(p.Path)
	if err != nil {
		return xferv3.WhoBinding{}, err
	}
	return xferv3.WhoBinding{Issuer: p.Host, Generation: key.Generation, Project: project, Scope: p.Scope}, nil
}

// Dial starts the opening budget before looking up keys or waiting on locks.
// A shorter deadline supplied by the caller includes writer admission too.
func (p *Provider) Dial(ctx context.Context, b linkipc.Binding, openBy time.Time) (*Exchange, error) {
	x := newExchange(ctx, p)
	opening, cancel := context.WithDeadline(x.ctx, openBy)
	defer cancel()
	if err := x.register(opening, b); err != nil {
		_ = x.Close()
		return nil, err
	}
	if err := opening.Err(); err != nil {
		_ = x.Close()
		return nil, err
	}
	conn, err := linkipc.DialCompanion(x.ctx, linkipc.Request{Service: b.Service, Binding: b.ID, Budget: time.Until(openBy)})
	if err != nil {
		_ = x.Close()
		return nil, fmt.Errorf("%w: cannot open %s to %s: %w", ErrUnavailable, b.Service, b.Host, err)
	}
	return x.authenticate(conn, true, openBy)
}

// Accept checks the service and opaque local binding before entering the
// caller's admission function. No handshake bytes flow inside that function.
func (p *Provider) Accept(ctx context.Context, pending *linkipc.Pending, service linkipc.Service, admit func(context.Context, linkipc.Binding) error) (*Exchange, error) {
	x := newExchange(ctx, p)
	end := time.Now().Add(Opening)
	conn, err := pending.Open(x.ctx, func(opening context.Context, req linkipc.Request) error {
		if req.Service != service {
			return linkipc.RefusalService
		}
		for _, b := range p.Bindings(service) {
			if b.ID != req.Binding {
				continue
			}
			if _, err := p.Project(b); err != nil {
				return linkipc.RefusalBinding
			}
			if _, err := xferv3.ParseHost(b.Host); err != nil {
				return linkipc.RefusalBinding
			}
			if err := admit(opening, b); err != nil {
				return err
			}
			return x.register(opening, b)
		}
		return linkipc.RefusalBinding
	})
	if err != nil {
		_ = x.Close()
		return nil, err
	}
	return x.authenticate(conn, false, end)
}
